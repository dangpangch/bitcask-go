package bitcask

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func openTestDB(t *testing.T, opts Options) *DB {
	t.Helper()
	db, err := Open(opts)
	if err != nil {
		t.Fatalf("Open(%q): %v", opts.DirPath, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestPutGetDelete(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})

	if err := db.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := db.Get([]byte("k"))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, []byte("v")) {
		t.Fatalf("Get = %q, want %q", got, "v")
	}

	if err := db.Put([]byte("k"), []byte("v2")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	got, err = db.Get([]byte("k"))
	if err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("Get after overwrite = %q, %v", got, err)
	}

	if err := db.Delete([]byte("k")); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := db.Get([]byte("k")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Get after delete error = %v, want ErrKeyNotFound", err)
	}
	if err := db.Delete([]byte("k")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Delete missing error = %v, want ErrKeyNotFound", err)
	}

	if err := db.Put(nil, []byte("v")); !errors.Is(err, ErrKeyIsEmpty) {
		t.Fatalf("Put empty key error = %v", err)
	}
	if _, err := db.Get(nil); !errors.Is(err, ErrKeyIsEmpty) {
		t.Fatalf("Get empty key error = %v", err)
	}
	if err := db.Delete(nil); !errors.Is(err, ErrKeyIsEmpty) {
		t.Fatalf("Delete empty key error = %v", err)
	}
}

func TestEmptyValueAndResurrect(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})

	if err := db.Put([]byte("empty"), []byte{}); err != nil {
		t.Fatalf("Put empty value: %v", err)
	}
	got, err := db.Get([]byte("empty"))
	if err != nil || len(got) != 0 {
		t.Fatalf("Get empty value = %q, %v", got, err)
	}

	if err := db.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete([]byte("k")); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Get([]byte("k")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("Get after resurrect = %q, %v", got, err)
	}
}

func TestReopenPersistence(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k2"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete([]byte("k1")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db2, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, err := db2.Get([]byte("k2")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("Get k2 after reopen = %q, %v", got, err)
	}
	if _, err := db2.Get([]byte("k1")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("deleted key after reopen error = %v", err)
	}
	if err := db2.Put([]byte("k3"), []byte("v3")); err != nil {
		t.Fatal(err)
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}

	db3, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer db3.Close()
	if got, err := db3.Get([]byte("k3")); err != nil || !bytes.Equal(got, []byte("v3")) {
		t.Fatalf("Get k3 after second reopen = %q, %v", got, err)
	}
}

func TestGetReturnsCopy(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	if err := db.Put([]byte("k"), []byte("original")); err != nil {
		t.Fatal(err)
	}
	got, err := db.Get([]byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	got[0] = 'X'
	again, err := db.Get([]byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, []byte("original")) {
		t.Fatalf("Get returned aliased bytes: %q", again)
	}
}

func TestCloseIdempotentAndErrorsAfterClose(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := db.Get([]byte("k")); !errors.Is(err, ErrDBClosed) {
		t.Fatalf("Get after close error = %v", err)
	}
	if err := db.Put([]byte("k"), []byte("v")); !errors.Is(err, ErrDBClosed) {
		t.Fatalf("Put after close error = %v", err)
	}
	if err := db.Delete([]byte("k")); !errors.Is(err, ErrDBClosed) {
		t.Fatalf("Delete after close error = %v", err)
	}
	if err := db.Sync(); !errors.Is(err, ErrDBClosed) {
		t.Fatalf("Sync after close error = %v", err)
	}
}

func TestDirLocked(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Options{DirPath: dir}); !errors.Is(err, ErrDBLocked) {
		t.Fatalf("second Open error = %v, want ErrDBLocked", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatalf("Open after unlock: %v", err)
	}
	defer db2.Close()
}

func TestOptionsValidation(t *testing.T) {
	if _, err := Open(Options{}); !errors.Is(err, ErrDirPathEmpty) {
		t.Fatalf("empty DirPath error = %v", err)
	}
	if _, err := Open(Options{DirPath: t.TempDir(), DataFileSize: -1}); !errors.Is(err, ErrOptionsInvalid) {
		t.Fatalf("negative DataFileSize error = %v", err)
	}
	if _, err := Open(Options{DirPath: t.TempDir(), FdCacheSize: -1}); !errors.Is(err, ErrOptionsInvalid) {
		t.Fatalf("negative FdCacheSize error = %v", err)
	}
}

func TestRotationAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 100}
	db := openTestDB(t, opts)

	for i := 0; i < 10; i++ {
		key := []byte(fmt.Sprintf("k%02d", i))
		value := bytes.Repeat([]byte("v"), 20)
		if err := db.Put(key, value); err != nil {
			t.Fatalf("Put %s: %v", key, err)
		}
	}
	ids, err := fileIDsFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 2 {
		t.Fatalf("data files = %d, want rotation across multiple files", len(ids))
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2 := openTestDB(t, opts)
	for i := 0; i < 10; i++ {
		key := []byte(fmt.Sprintf("k%02d", i))
		want := bytes.Repeat([]byte("v"), 20)
		got, err := db2.Get(key)
		if err != nil {
			t.Fatalf("Get %s after reopen: %v", key, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Get %s = %q", key, got)
		}
	}
}

func TestSyncWritesAndLargeValue(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, Options{DirPath: dir, SyncWrites: true})

	large := bytes.Repeat([]byte("x"), 1<<20)
	if err := db.Put([]byte("large"), large); err != nil {
		t.Fatalf("Put large: %v", err)
	}
	if err := db.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got, err := db.Get([]byte("large"))
	if err != nil {
		t.Fatalf("Get large: %v", err)
	}
	if !bytes.Equal(got, large) {
		t.Fatal("large value mismatch")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, Options{DirPath: dir})
	got, err = db2.Get([]byte("large"))
	if err != nil || !bytes.Equal(got, large) {
		t.Fatalf("large value after reopen: %v", err)
	}
}

func TestConcurrentReadWrite(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, Options{DirPath: dir, DataFileSize: 512})

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			key := []byte(fmt.Sprintf("key-%d", w))
			value := []byte(fmt.Sprintf("value-%d", w))
			for i := 0; i < 200; i++ {
				if err := db.Put(key, value); err != nil {
					t.Errorf("Put: %v", err)
					return
				}
				got, err := db.Get(key)
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				if !bytes.Equal(got, value) {
					t.Errorf("Get = %q, want %q", got, value)
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if _, err := db.Get([]byte("key-0")); err != nil && !errors.Is(err, ErrKeyNotFound) {
					t.Errorf("reader Get: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestPutCopiesKeyAndValue(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})

	key := []byte("mutable-key")
	value := []byte("mutable-value")
	if err := db.Put(key, value); err != nil {
		t.Fatal(err)
	}
	copy(key, []byte("XXXXXXX-key"))
	copy(value, []byte("XXXXXXXXXXXXX"))

	got, err := db.Get([]byte("mutable-key"))
	if err != nil {
		t.Fatalf("Get after caller mutated its buffers: %v", err)
	}
	if !bytes.Equal(got, []byte("mutable-value")) {
		t.Fatalf("Get = %q, want %q", got, "mutable-value")
	}
}
