package bitcask

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func dataBytes(t *testing.T, dir string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if _, ok := parseFileID(e.Name(), dataFileSuffix); !ok {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		total += fi.Size()
	}
	return total
}

func TestMergePreservesDataAndReclaimsSpace(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 512}
	db := openTestDB(t, opts)

	const nkeys = 30
	for i := 0; i < nkeys; i++ {
		key := []byte(fmt.Sprintf("key-%02d", i))
		for v := 0; v < 5; v++ {
			if err := db.Put(key, []byte(fmt.Sprintf("value-%02d-%02d", i, v))); err != nil {
				t.Fatalf("Put: %v", err)
			}
		}
	}
	ids, err := fileIDsFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 3 {
		t.Fatalf("expected multiple data files, got %d", len(ids))
	}
	before := dataBytes(t, dir)

	if err := db.Merge(); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	after := dataBytes(t, dir)
	if after >= before {
		t.Fatalf("merge did not reclaim space: before=%d after=%d", before, after)
	}
	if _, err := os.Stat(filepath.Join(dir, mergeDirName)); !os.IsNotExist(err) {
		t.Fatalf("merge directory should be removed, stat err = %v", err)
	}

	check := func(db *DB) {
		t.Helper()
		for i := 0; i < nkeys; i++ {
			key := []byte(fmt.Sprintf("key-%02d", i))
			want := []byte(fmt.Sprintf("value-%02d-%02d", i, 4))
			got, err := db.Get(key)
			if err != nil {
				t.Fatalf("Get %s: %v", key, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("Get %s = %q, want %q", key, got, want)
			}
		}
	}
	check(db)

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2 := openTestDB(t, opts)
	check(db2)
}

func TestMergeNoImmutableFiles(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, Options{DirPath: dir})

	for i := 0; i < 3; i++ {
		if err := db.Put([]byte(fmt.Sprintf("k%d", i)), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	before := dataBytes(t, dir)
	if err := db.Merge(); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if after := dataBytes(t, dir); after != before {
		t.Fatalf("no-op merge changed data bytes: before=%d after=%d", before, after)
	}
	if _, err := os.Stat(filepath.Join(dir, mergeDirName)); !os.IsNotExist(err) {
		t.Fatal("no-op merge should not leave a merge directory")
	}
}

func TestMergeRemovesDeletedKeys(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 128}
	db := openTestDB(t, opts)

	const nkeys = 20
	for i := 0; i < nkeys; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key-%02d", i)), bytes.Repeat([]byte("v"), 20)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if err := db.Delete([]byte(fmt.Sprintf("key-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.Merge(); err != nil {
		t.Fatalf("Merge: %v", err)
	}

	verify := func(db *DB) {
		t.Helper()
		for i := 0; i < 10; i++ {
			if _, err := db.Get([]byte(fmt.Sprintf("key-%02d", i))); !errors.Is(err, ErrKeyNotFound) {
				t.Fatalf("deleted key-%02d error = %v", i, err)
			}
		}
		for i := 10; i < nkeys; i++ {
			if got, err := db.Get([]byte(fmt.Sprintf("key-%02d", i))); err != nil || len(got) != 20 {
				t.Fatalf("key-%02d = %q, %v", i, got, err)
			}
		}
	}
	verify(db)

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	verify(openTestDB(t, opts))
}

func TestMergeConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 1024}
	db := openTestDB(t, opts)

	for i := 0; i < 50; i++ {
		if err := db.Put([]byte(fmt.Sprintf("base-%02d", i)), []byte("base-value")); err != nil {
			t.Fatal(err)
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			key := []byte(fmt.Sprintf("live-%d", i%10))
			if err := db.Put(key, []byte("live-value")); err != nil {
				t.Errorf("concurrent Put: %v", err)
				return
			}
		}
	}()

	time.Sleep(10 * time.Millisecond)
	if err := db.Merge(); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	close(stop)
	wg.Wait()

	for i := 0; i < 50; i++ {
		key := []byte(fmt.Sprintf("base-%02d", i))
		if got, err := db.Get(key); err != nil || !bytes.Equal(got, []byte("base-value")) {
			t.Fatalf("Get %s = %q, %v", key, got, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, opts)
	for i := 0; i < 50; i++ {
		key := []byte(fmt.Sprintf("base-%02d", i))
		if got, err := db2.Get(key); err != nil || !bytes.Equal(got, []byte("base-value")) {
			t.Fatalf("Get %s after reopen = %q, %v", key, got, err)
		}
	}
}

func setupMergeScenario(t *testing.T) (string, Options, []uint32) {
	t.Helper()
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 256, SyncWrites: true}
	db, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key-%02d", i)), []byte(fmt.Sprintf("value-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := fileIDsFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 3 {
		t.Fatalf("expected multiple data files, got %d", len(ids))
	}
	old := ids[:len(ids)-1]
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, opts, old
}

func checkMergeValues(t *testing.T, db *DB) {
	t.Helper()
	for i := 0; i < 40; i++ {
		key := []byte(fmt.Sprintf("key-%02d", i))
		want := []byte(fmt.Sprintf("value-%02d", i))
		got, err := db.Get(key)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("Get %s = %q, %v", key, got, err)
		}
	}
}

func TestMergeStageThenRecover(t *testing.T) {
	dir, opts, old := setupMergeScenario(t)

	db, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.stageMerge(old)
	if err != nil {
		t.Fatalf("stageMerge: %v", err)
	}
	if len(res.ids) == 0 {
		t.Fatal("stageMerge staged no files")
	}
	// Simulate a crash after the commit point: the marker stays and the
	// install never runs in this process.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, opts)
	checkMergeValues(t, db2)
	if _, err := os.Stat(filepath.Join(dir, mergeDirName)); !os.IsNotExist(err) {
		t.Fatal("recovery should have removed the merge directory")
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}

	db3 := openTestDB(t, opts)
	checkMergeValues(t, db3)
}

func TestMergeRecoverPartialInstall(t *testing.T) {
	dir, opts, old := setupMergeScenario(t)

	db, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.stageMerge(old); err != nil {
		t.Fatalf("stageMerge: %v", err)
	}

	// Move the first staged file pair into the main directory, simulating a
	// crash in the middle of the install.
	first := old[0]
	mergeDir := filepath.Join(dir, mergeDirName)
	for _, name := range []string{hintFileName(first), dataFileName(first)} {
		if err := os.Rename(filepath.Join(mergeDir, name), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, opts)
	checkMergeValues(t, db2)
	if _, err := os.Stat(mergeDir); !os.IsNotExist(err) {
		t.Fatal("recovery should have removed the merge directory")
	}
}

func TestStartupRemovesUncommittedMergeDir(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(Options{DirPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	mergeDir := filepath.Join(dir, mergeDirName)
	if err := os.MkdirAll(mergeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mergeDir, dataFileName(0)), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, Options{DirPath: dir})
	if got, err := db2.Get([]byte("k")); err != nil || !bytes.Equal(got, []byte("v")) {
		t.Fatalf("Get k = %q, %v", got, err)
	}
	if _, err := os.Stat(mergeDir); !os.IsNotExist(err) {
		t.Fatal("startup should remove an uncommitted merge directory")
	}
}
