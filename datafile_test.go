package bitcask

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDataFileAppendAndReopen(t *testing.T) {
	dir := t.TempDir()
	df, err := openDataFile(dir, 0)
	if err != nil {
		t.Fatalf("openDataFile: %v", err)
	}

	rec1 := mustEncode(t, recordTypeNormal, []byte("k1"), []byte("v1"), 1)
	rec2 := mustEncode(t, recordTypeNormal, []byte("k2"), []byte("v2"), 2)
	if err := df.write(rec1); err != nil {
		t.Fatalf("write rec1: %v", err)
	}
	if err := df.write(rec2); err != nil {
		t.Fatalf("write rec2: %v", err)
	}
	if want := int64(len(rec1) + len(rec2)); df.writeOffset != want {
		t.Fatalf("writeOffset = %d, want %d", df.writeOffset, want)
	}
	if err := df.sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if err := df.close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	onDisk, err := os.ReadFile(filepath.Join(dir, "000000000.data"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(onDisk, append(append([]byte{}, rec1...), rec2...)) {
		t.Fatal("on-disk bytes do not match appended records")
	}

	reopened, err := openDataFile(dir, 0)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.close()
	if reopened.writeOffset != int64(len(onDisk)) {
		t.Fatalf("reopened writeOffset = %d, want %d", reopened.writeOffset, len(onDisk))
	}

	rec3 := mustEncode(t, recordTypeDelete, []byte("k1"), nil, 3)
	if err := reopened.write(rec3); err != nil {
		t.Fatalf("write rec3: %v", err)
	}
	if want := int64(len(onDisk) + len(rec3)); reopened.writeOffset != want {
		t.Fatalf("writeOffset after reopen = %d, want %d", reopened.writeOffset, want)
	}
}

func TestFdCacheReusesAndDiscards(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "000000000.data"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	c := newFdCache(dir, 2)
	f1, rel1, err := c.acquire(0)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	f2, rel2, err := c.acquire(0)
	if err != nil {
		t.Fatalf("acquire again: %v", err)
	}
	if f1 != f2 {
		t.Fatal("expected the cached handle to be reused")
	}
	if len(c.files) != 1 {
		t.Fatalf("cached files = %d, want 1", len(c.files))
	}

	rel1()
	rel2()
	c.discard(0)
	if len(c.files) != 0 {
		t.Fatalf("cached files after discard = %d, want 0", len(c.files))
	}

	f3, rel3, err := c.acquire(0)
	if err != nil {
		t.Fatalf("acquire after discard: %v", err)
	}
	if f3 == f1 {
		t.Fatal("expected a fresh handle after discard")
	}
	rel3()
	if err := c.closeAll(); err != nil {
		t.Fatalf("closeAll: %v", err)
	}
}

func TestFdCacheEvictionAndDiscardWhileReferenced(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"000000000.data", "000000001.data"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	c := newFdCache(dir, 1)
	_, rel0, err := c.acquire(0)
	if err != nil {
		t.Fatalf("acquire 0: %v", err)
	}
	rel0()

	f1, rel1, err := c.acquire(1)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	if len(c.files) != 1 {
		t.Fatalf("cached files = %d, want 1", len(c.files))
	}
	rel1()

	c.discard(0)
	if _, ok := c.files[0]; ok {
		t.Fatal("file 0 should have been evicted")
	}

	held, relHeld, err := c.acquire(1)
	if err != nil {
		t.Fatalf("acquire 1 again: %v", err)
	}
	_ = f1
	c.discard(1)
	if len(c.files) != 1 {
		t.Fatal("referenced handle must not be removed on discard")
	}
	relHeld()
	if len(c.files) != 0 {
		t.Fatal("handle should be closed after last release")
	}
	if _, err := held.Stat(); err == nil {
		t.Fatal("handle should be closed")
	}
}
