package bitcask

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestBatchCommitVisibility(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})

	batch := db.NewWriteBatch()
	if err := batch.Put([]byte("k1"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Put([]byte("k2"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if got, err := batch.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("batch.Get k1 = %q, %v", got, err)
	}
	if _, err := db.Get([]byte("k1")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("uncommitted key visible, error = %v", err)
	}
	if err := batch.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got, err := db.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("Get k1 after commit = %q, %v", got, err)
	}
	if _, err := batch.Get([]byte("k1")); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("committed batch Get error = %v", err)
	}
}

func TestBatchDeleteAndOrdering(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	if err := db.Put([]byte("k"), []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("k3"), []byte("old3")); err != nil {
		t.Fatal(err)
	}

	batch := db.NewWriteBatch()
	if err := batch.Delete([]byte("missing")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Delete missing error = %v", err)
	}
	if err := batch.Delete([]byte("k")); err != nil {
		t.Fatal(err)
	}
	if _, err := batch.Get([]byte("k")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("batch.Get deleted key error = %v", err)
	}
	if err := batch.Put([]byte("k"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Delete([]byte("k3")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Put([]byte("k3"), []byte("new3")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Commit(); err != nil {
		t.Fatal(err)
	}

	if got, err := db.Get([]byte("k")); err != nil || !bytes.Equal(got, []byte("new")) {
		t.Fatalf("k = %q, %v", got, err)
	}
	if got, err := db.Get([]byte("k3")); err != nil || !bytes.Equal(got, []byte("new3")) {
		t.Fatalf("k3 = %q, %v", got, err)
	}
}

func TestBatchDuplicatePutWinsLast(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	batch := db.NewWriteBatch()
	if err := batch.Put([]byte("k"), []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Put([]byte("k"), []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if got, err := batch.Get([]byte("k")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("overlay = %q, %v", got, err)
	}
	if err := batch.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Get([]byte("k")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("Get = %q, %v", got, err)
	}
}

func TestBatchEmptyAndClosed(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	batch := db.NewWriteBatch()
	if err := batch.Commit(); err != nil {
		t.Fatalf("empty Commit: %v", err)
	}
	if err := batch.Commit(); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("second Commit error = %v", err)
	}
	if err := batch.Put([]byte("k"), []byte("v")); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("Put after commit error = %v", err)
	}
	if err := batch.Delete([]byte("k")); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("Delete after commit error = %v", err)
	}
	if _, err := batch.Get([]byte("k")); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("Get after commit error = %v", err)
	}
}

func TestBatchCloseDiscards(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	batch := db.NewWriteBatch()
	if err := batch.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := batch.Close(); err != nil {
		t.Fatal(err)
	}
	if err := batch.Commit(); !errors.Is(err, ErrBatchClosed) {
		t.Fatalf("Commit after Close error = %v", err)
	}
	if _, err := db.Get([]byte("k")); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("discarded write visible, error = %v", err)
	}
}

func TestBatchPersistence(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir}
	db := openTestDB(t, opts)

	batch := db.NewWriteBatch()
	for i := 0; i < 20; i++ {
		if err := batch.Put([]byte(fmt.Sprintf("k%02d", i)), []byte(fmt.Sprintf("v%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2 := openTestDB(t, opts)
	for i := 0; i < 20; i++ {
		want := []byte(fmt.Sprintf("v%02d", i))
		if got, err := db2.Get([]byte(fmt.Sprintf("k%02d", i))); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("k%02d = %q, %v", i, got, err)
		}
	}
}

func TestBatchAtomicVisibility(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(stop)
		for i := 0; i < 200; i++ {
			v := []byte(fmt.Sprintf("v-%d", i))
			batch := db.NewWriteBatch()
			if err := batch.Put([]byte("a"), v); err != nil {
				t.Errorf("Put a: %v", err)
				return
			}
			if err := batch.Put([]byte("b"), v); err != nil {
				t.Errorf("Put b: %v", err)
				return
			}
			if err := batch.Commit(); err != nil {
				t.Errorf("Commit: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			// Hold the shared lock while reading both entries: Batch.Commit
			// takes the exclusive lock, so no commit can land between them.
			db.mu.RLock()
			ea, oka := db.index.Get([]byte("a"))
			eb, okb := db.index.Get([]byte("b"))
			var a, b []byte
			var errA, errB error
			if oka {
				a, errA = db.readValue(ea)
			} else {
				errA = ErrKeyNotFound
			}
			if okb {
				b, errB = db.readValue(eb)
			} else {
				errB = ErrKeyNotFound
			}
			db.mu.RUnlock()

			if errA == nil && errB == nil && !bytes.Equal(a, b) {
				t.Errorf("torn batch observed: a=%q b=%q", a, b)
				return
			}
		}
	}()
	wg.Wait()

	a, err := db.Get([]byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.Get([]byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("final values differ: %q vs %q", a, b)
	}
}

func TestIteratorEmpty(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	it := db.NewIterator()
	defer it.Close()

	if it.Valid() {
		t.Fatal("empty database iterator should be invalid")
	}
	if it.Key() != nil {
		t.Fatal("Key on invalid iterator should be nil")
	}
	if _, err := it.Value(); !errors.Is(err, ErrInvalidIterator) {
		t.Fatalf("Value error = %v", err)
	}
	it.Rewind()
	it.Next()
	it.Seek([]byte("x"))
	if it.Valid() {
		t.Fatal("iterator should still be invalid")
	}
}

func TestIteratorFullScan(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	for _, kv := range [][2]string{{"c", "vc"}, {"a", "va"}, {"b", "vb"}} {
		if err := db.Put([]byte(kv[0]), []byte(kv[1])); err != nil {
			t.Fatal(err)
		}
	}

	it := db.NewIterator()
	defer it.Close()

	var keys, values []string
	for it.Rewind(); it.Valid(); it.Next() {
		keys = append(keys, string(it.Key()))
		v, err := it.Value()
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, string(v))
	}
	if fmt.Sprint(keys) != "[a b c]" {
		t.Fatalf("keys = %v", keys)
	}
	if fmt.Sprint(values) != "[va vb vc]" {
		t.Fatalf("values = %v", values)
	}

	// Rewind must allow a second pass.
	it.Rewind()
	if !it.Valid() || string(it.Key()) != "a" {
		t.Fatalf("Rewind did not reset the iterator")
	}
}

func TestIteratorSeek(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	for _, k := range []string{"a", "c", "e"} {
		if err := db.Put([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}

	it := db.NewIterator()
	defer it.Close()

	cases := []struct {
		seek string
		want string
		ok   bool
	}{
		{"", "a", true},
		{"a", "a", true},
		{"b", "c", true},
		{"c", "c", true},
		{"d", "e", true},
		{"e", "e", true},
		{"z", "", false},
	}
	for _, c := range cases {
		it.Seek([]byte(c.seek))
		if it.Valid() != c.ok {
			t.Fatalf("Seek(%q) valid = %v, want %v", c.seek, it.Valid(), c.ok)
		}
		if c.ok && string(it.Key()) != c.want {
			t.Fatalf("Seek(%q) key = %q, want %q", c.seek, it.Key(), c.want)
		}
	}

	it.Seek([]byte("e"))
	it.Next()
	if it.Valid() {
		t.Fatal("Next past the last key should be invalid")
	}
}

func TestIteratorDoesNotBlockWriters(t *testing.T) {
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 256}
	db := openTestDB(t, opts)
	for i := 0; i < 16; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key-%02d", i)), bytes.Repeat([]byte("v"), 16)); err != nil {
			t.Fatal(err)
		}
	}
	if ids, err := fileIDsFromDir(dir); err != nil || len(ids) < 2 {
		t.Fatalf("expected rotated files, got %v (%v)", ids, err)
	}

	it := db.NewIterator()
	defer it.Close()
	if !it.Valid() {
		t.Fatal("iterator should see keys")
	}

	// Writes take the shared lock too, so they must not wait for the iterator.
	done := make(chan error, 1)
	go func() { done <- db.Put([]byte("key-00"), []byte("updated")) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Put during iteration: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Put blocked while an iterator was open")
	}

	// The snapshot keeps the value captured at creation.
	var snapshot []byte
	for it.Rewind(); it.Valid(); it.Next() {
		if string(it.Key()) == "key-00" {
			v, err := it.Value()
			if err != nil {
				t.Fatal(err)
			}
			snapshot = v
		}
	}
	if !bytes.Equal(snapshot, bytes.Repeat([]byte("v"), 16)) {
		t.Fatalf("snapshot value = %q, want the original", snapshot)
	}
	if got, err := db.Get([]byte("key-00")); err != nil || !bytes.Equal(got, []byte("updated")) {
		t.Fatalf("live value = %q, %v", got, err)
	}

	// Merge install still needs the exclusive lock, so it must wait.
	mergeDone := make(chan error, 1)
	go func() { mergeDone <- db.Merge() }()
	select {
	case err := <-mergeDone:
		t.Fatalf("Merge completed while an iterator held the shared lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	it.Close()
	select {
	case err := <-mergeDone:
		if err != nil {
			t.Fatalf("Merge after iterator close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Merge did not complete after iterator close")
	}
}

func TestIteratorAfterDBClosed(t *testing.T) {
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

	it := db.NewIterator()
	defer it.Close()
	if it.Valid() {
		t.Fatal("iterator over a closed database should be empty")
	}
	if _, err := it.Value(); !errors.Is(err, ErrInvalidIterator) {
		t.Fatalf("Value error = %v", err)
	}
}

func TestIteratorCloseIdempotent(t *testing.T) {
	db := openTestDB(t, Options{DirPath: t.TempDir()})
	if err := db.Put([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	it := db.NewIterator()
	it.Close()
	it.Close()

	if it.Valid() || it.Key() != nil {
		t.Fatal("closed iterator should be invalid")
	}
	if _, err := it.Value(); !errors.Is(err, ErrInvalidIterator) {
		t.Fatalf("Value after Close error = %v", err)
	}
	it.Next()
	it.Rewind()
	if it.Valid() {
		t.Fatal("closed iterator must stay invalid")
	}
}

func TestIteratorWithOrderedIndex(t *testing.T) {
	for name, newIndex := range map[string]func() Index{
		"ART":   func() Index { return NewART() },
		"BTree": func() Index { return NewBTree() },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db := openTestDB(t, Options{DirPath: dir, Index: newIndex()})
			for _, k := range []string{"delta", "alpha", "charlie", "bravo"} {
				if err := db.Put([]byte(k), []byte("v-"+k)); err != nil {
					t.Fatal(err)
				}
			}

			it := db.NewIterator()
			var keys []string
			for it.Rewind(); it.Valid(); it.Next() {
				keys = append(keys, string(it.Key()))
				if _, err := it.Value(); err != nil {
					t.Fatalf("Value(%s): %v", it.Key(), err)
				}
			}
			it.Close()
			want := "[alpha bravo charlie delta]"
			if fmt.Sprint(keys) != want {
				t.Fatalf("keys = %v, want %s", keys, want)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
