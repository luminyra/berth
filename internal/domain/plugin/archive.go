package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// Archive is an npm package tarball, read into memory.
type Archive struct {
	// Files are the package's regular files by their path inside it,
	// without npm's leading "package/".
	Files map[string][]byte
}

// Limits bound what ReadArchive accepts.
const (
	MaxArchiveFiles = 2000
	MaxArchiveBytes = 50 << 20
)

// Integrity returns the sha512 integrity of b, as npm writes it:
// sha512-<base64>.
func Integrity(b []byte) string {
	sum := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

// CheckIntegrity reports whether b matches want, a sha512 integrity. A
// string that names several hashes, as SRI allows, matches when any sha512
// among them does; other algorithms are not accepted.
func CheckIntegrity(b []byte, want string) error {
	_, err := VerifiedIntegrity(b, want)
	return err
}

// VerifiedIntegrity returns only the digest of the supplied bytes. An SRI
// list can describe several archives and cannot identify one host cache.
func VerifiedIntegrity(b []byte, want string) (string, error) {
	got := Integrity(b)
	matched, any := false, false
	for f := range strings.FieldsSeq(want) {
		if !strings.HasPrefix(f, "sha512-") {
			continue
		}
		any = true
		if subtle.ConstantTimeCompare([]byte(f), []byte(got)) == 1 {
			matched = true
		}
	}
	if !any {
		return "", BadManifest("the package has no sha512 integrity")
	}
	if !matched {
		return "", ErrIntegrity
	}
	return got, nil
}

// ReadArchive reads a gzipped npm tarball. It keeps regular files only,
// refuses paths that leave the package, and bounds the number and size of
// files.
func ReadArchive(tgz []byte) (*Archive, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, BadManifest("the package is not a gzipped tarball")
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(io.LimitReader(gz, MaxArchiveBytes+1))
	a := &Archive{Files: map[string][]byte{}}
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, BadManifest("the package tarball is broken: " + err.Error())
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := h.Name
		// npm packs every file under one top directory, "package/" as a
		// rule; strip whichever it is.
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		} else {
			continue
		}
		name = path.Clean(name)
		if !safePath(name) {
			return nil, BadManifest(fmt.Sprintf("the package holds a file outside it: %q", h.Name))
		}
		if len(a.Files) >= MaxArchiveFiles {
			return nil, BadManifest("the package holds too many files")
		}
		total += h.Size
		if h.Size < 0 || total > MaxArchiveBytes {
			return nil, BadManifest("the package is too large")
		}
		data, err := io.ReadAll(io.LimitReader(tr, h.Size))
		if err != nil {
			return nil, BadManifest("the package tarball is broken: " + err.Error())
		}
		a.Files[name] = data
	}
	if _, ok := a.Files["package.json"]; !ok {
		return nil, BadManifest("the package has no package.json")
	}
	return a, nil
}

// Has reports whether the archive holds name.
func (a *Archive) Has(name string) bool {
	_, ok := a.Files[name]
	return ok
}
