package blobs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/luminyra/berth/internal/adapter/blobs"
)

func TestDirConcurrentPut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := blobs.Dir(dir)
	data := bytes.Repeat([]byte("same package"), 1024)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := store.Put(t.Context(), "package.tgz", data, "application/gzip"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := os.ReadFile(filepath.Join(dir, "package.tgz"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("package after concurrent writes: length %d, %v", len(got), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files after publish: %v, %v", entries, err)
	}
}

func TestDirKeepsBlobsUnderRoot(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "file"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	store := blobs.Dir(dir)
	if r, _, err := store.Get(t.Context(), "link/file"); err == nil {
		_ = r.Close()
		t.Error("read outside the blob directory")
	}
	if err := store.Put(t.Context(), "link/file", []byte("changed"), "text/plain"); err == nil {
		t.Error("wrote outside the blob directory")
	}
}
