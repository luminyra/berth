//go:build integration

package plugins_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
)

type inspectFunc func()

func (f inspectFunc) Inspect(context.Context, plugins.Package) ([]plugin.Tool, error) {
	f()
	return nil, nil
}

func notesArchive(t *testing.T, page string) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(testkit.Root(), "testdata", "notes"))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "page", "index.html"), []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	return testkit.Pack(t, dir)
}

func checkPublishedFiles(t *testing.T, s *plugins.Service, store plugins.Store, want []byte) {
	t.Helper()
	ctx := t.Context()
	v, err := store.Version(ctx, "notes", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Package(ctx, v)
	if err != nil || !bytes.Equal(p.Tarball, want) || p.Integrity != plugin.Integrity(want) {
		t.Fatalf("wrong package, error %v", err)
	}
	key, err := s.PageFileOf(ctx, v.PluginID, v.Version, "page/index.html")
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Blob(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(r)
	if err := errors.Join(err, r.Close()); err != nil || string(page) != "published" {
		t.Fatalf("page %q, %v", page, err)
	}
}

// Both imports check availability before the winner publishes. Even a
// single integrity string covering both archives must not alias the keys.
func TestConcurrentPackagePublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	winner, loser := notesArchive(t, "published"), notesArchive(t, "conflicting")
	integrity := plugin.Integrity(winner) + " " + plugin.Integrity(loser)
	var s *plugins.Service
	first := true
	inspect := inspectFunc(func() {
		if first {
			first = false
			if _, err := s.Import(ctx, "notes", winner, integrity, true); err != nil {
				t.Fatal(err)
			}
		}
	})
	var err error
	s, err = plugins.New(plugins.Options{Store: f.store, Blobs: blobs.Dir(t.TempDir()), IDs: ids.V7{}, Runtime: &f.runtime, Sealer: noSeal{}, Inspector: inspect})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Import(ctx, "notes", loser, integrity, true); !errors.Is(err, plugin.ErrConflict) {
		t.Fatalf("concurrent import: %v", err)
	}
	checkPublishedFiles(t, s, f.store, winner)
}

func TestLegacyPackageKeys(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	tgz := notesArchive(t, "published")
	dir := blobs.Dir(t.TempDir())
	s, err := plugins.New(plugins.Options{Store: f.store, Blobs: dir, IDs: ids.V7{}, Runtime: &f.runtime, Sealer: noSeal{}})
	if err != nil {
		t.Fatal(err)
	}
	m := &plugin.Manifest{ID: "notes", Name: "Notes", Runtime: plugin.Hosted, Version: "1.0.0", Pages: []plugin.Page{{ID: "main", File: "page/index.html"}}}
	v := plugin.Version{PluginID: m.ID, Version: m.Version, Integrity: plugin.Integrity(tgz), Review: plugin.Approved, Manifest: m, CreatedAt: time.Now()}
	if err := f.store.AddVersion(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := dir.Put(ctx, "packages/notes/1.0.0/package.tgz", tgz, "application/gzip"); err != nil {
		t.Fatal(err)
	}
	if err := dir.Put(ctx, "packages/notes/1.0.0/files/page/index.html", []byte("published"), "text/html"); err != nil {
		t.Fatal(err)
	}
	checkPublishedFiles(t, s, f.store, tgz)
}

type registryFetch func()

func (f registryFetch) Get(context.Context, string, int64) ([]byte, error) {
	f()
	return []byte(`{"plugins":[{"id":"notes","runtime":"remote","version":"1.0.0","manifest":{"name":"Notes","url":"https://example.invalid/mcp"}}]}`), nil
}

func TestSourceChangesDuringSync(t *testing.T) {
	for _, change := range []string{"delete", "untrust"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newFixture(t)
			src := plugin.Source{ID: "market", URL: "https://example.invalid/registry.json", Trusted: true}
			if err := f.store.SaveSource(ctx, &src); err != nil {
				t.Fatal(err)
			}
			fetch := registryFetch(func() {
				if change == "delete" {
					if err := f.store.DeleteSource(ctx, src.ID); err != nil {
						t.Fatal(err)
					}
				} else {
					src.Trusted = false
					if err := f.store.SaveSource(ctx, &src); err != nil {
						t.Fatal(err)
					}
				}
			})
			s, err := plugins.New(plugins.Options{Store: f.store, Blobs: blobs.Dir(t.TempDir()), IDs: ids.V7{}, Runtime: &f.runtime, Sealer: noSeal{}, Fetcher: fetch})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Sync(ctx, src.ID); !errors.Is(err, plugin.ErrNotFound) {
				t.Fatalf("stale sync: %v", err)
			}
			if _, err := f.store.Version(ctx, "notes", "1.0.0"); !errors.Is(err, plugin.ErrNotFound) {
				t.Fatalf("published from stale source: %v", err)
			}
			current, err := f.store.Source(ctx, src.ID)
			if change == "delete" {
				if !errors.Is(err, plugin.ErrNotFound) {
					t.Fatalf("source restored: %+v, %v", current, err)
				}
				return
			}
			if err != nil || current.Trusted || !current.SyncedAt.IsZero() {
				t.Fatalf("stale source written: %+v, %v", current, err)
			}
			if _, err := s.Sync(ctx, src.ID); err != nil {
				t.Fatal(err)
			}
			v, err := f.store.Version(ctx, "notes", "1.0.0")
			if err != nil || v.Review != plugin.Pending {
				t.Fatalf("untrusted sync: %+v, %v", v, err)
			}
		})
	}
}
