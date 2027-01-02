// Package blobs keeps package tarballs and page files: in an S3 bucket
// through silo, or in a directory for development and tests.
package blobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/silo"
)

// Silo keeps blobs in a bucket.
type Silo struct {
	C *silo.Client
	// Prefix is prepended to every key, such as "berth/".
	Prefix string
}

var _ plugins.Blobs = Silo{}

func (s Silo) Put(ctx context.Context, key string, data []byte, contentType string) error {
	_, err := s.C.Put(ctx, s.Prefix+key, bytes.NewReader(data), int64(len(data)), silo.PutOptions{ContentType: contentType})
	return err
}

func (s Silo) Get(ctx context.Context, key string) (io.ReadCloser, string, error) {
	o, err := s.C.Get(ctx, s.Prefix+key, silo.GetOptions{})
	if errors.Is(err, silo.ErrNotFound) {
		return nil, "", plugin.ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return o.Body, o.ContentType, nil
}

// Delete removes a blob. One that is not there is no error.
func (s Silo) Delete(ctx context.Context, key string) error {
	return s.C.Delete(ctx, s.Prefix+key)
}

// Dir keeps blobs as files under a directory.
type Dir string

var _ plugins.Blobs = Dir("")

func localPath(key string) (string, error) {
	if !plugin.SafePath(key) {
		return "", plugin.ErrNotFound
	}
	return filepath.FromSlash(key), nil
}

func (d Dir) Put(_ context.Context, key string, data []byte, _ string) error {
	p, err := localPath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	// Identical packages can arrive concurrently. Each writer owns its
	// staging file until the atomic rename, even for the same key.
	tmp := filepath.Join(filepath.Dir(p), ".berth-"+rand.Text())
	defer func() { _ = root.Remove(tmp) }()
	if err := root.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return root.Rename(tmp, p)
}

func (d Dir) Get(_ context.Context, key string) (io.ReadCloser, string, error) {
	p, err := localPath(key)
	if err != nil {
		return nil, "", err
	}
	f, err := os.OpenInRoot(string(d), p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", plugin.ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	ct := mime.TypeByExtension(path.Ext(key))
	if ct == "" {
		ct = "application/octet-stream"
	}
	return f, ct, nil
}

// Delete removes a blob. One that is not there is no error.
func (d Dir) Delete(_ context.Context, key string) error {
	p, err := localPath(key)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(string(d))
	if err == nil {
		defer func() { _ = root.Close() }()
		err = root.Remove(p)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
