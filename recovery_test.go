package bitcask

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverTruncatedTail(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir, SyncWrites: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k2"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "000000000.data")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-5); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("Open after torn tail: %v", err)
	}
	if got, err := db2.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("k1 after recovery = %q, %v", got, err)
	}
	if _, err := db2.Get([]byte("k2")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("k2 should be gone, error = %v", err)
	}

	// The active file must have been truncated to the last complete record and
	// must accept new appends.
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	wantSize := int64(recordHeaderSize + len("k1") + len("v1"))
	if fi.Size() != wantSize {
		t.Fatalf("active file size after recovery = %d, want %d", fi.Size(), wantSize)
	}
	if err := db2.Put([]byte("k3"), []byte("v3")); err != nil {
		t.Fatalf("Put after recovery: %v", err)
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}

	db3, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db3.Close()
	if got, err := db3.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("k1 after reopen = %q, %v", got, err)
	}
	if got, err := db3.Get([]byte("k3")); err != nil || !bytes.Equal(got, []byte("v3")) {
		t.Fatalf("k3 after reopen = %q, %v", got, err)
	}
}

func TestRecoverCorruptActiveTail(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k2"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "000000000.data")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("Open after corrupt tail: %v", err)
	}
	defer db2.Close()
	if got, err := db2.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("k1 after recovery = %q, %v", got, err)
	}
	if _, err := db2.Get([]byte("k2")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("k2 should have been truncated, error = %v", err)
	}
}

func TestCorruptImmutableFileFailsOpen(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 60}
	db, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"k1", "k2", "k3"} {
		if err := db.Put([]byte(k), []byte("vv")); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ids, err := fileIDsFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 2 {
		t.Fatalf("expected rotated files, got %v", ids)
	}

	immutable := filepath.Join(dir, dataFileName(ids[0]))
	data, err := os.ReadFile(immutable)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(immutable, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(opts); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("Open with corrupt immutable file error = %v, want ErrCorrupted", err)
	}
}
