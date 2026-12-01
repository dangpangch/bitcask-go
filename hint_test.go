package bitcask

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHintFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	entries := []hintEntry{
		{key: []byte("alpha"), timestamp: 1, valueSize: 5, valuePos: 30},
		{key: []byte("beta"), timestamp: 2, valueSize: 0, valuePos: 40},
	}
	if err := writeHintFile(dir, 3, entries); err != nil {
		t.Fatalf("writeHintFile: %v", err)
	}

	got, ok := loadHintFile(dir, 3, 100)
	if !ok {
		t.Fatal("loadHintFile returned invalid")
	}
	if len(got) != len(entries) {
		t.Fatalf("entries = %d, want %d", len(got), len(entries))
	}
	for i := range entries {
		if !bytes.Equal(got[i].key, entries[i].key) ||
			got[i].timestamp != entries[i].timestamp ||
			got[i].valueSize != entries[i].valueSize ||
			got[i].valuePos != entries[i].valuePos {
			t.Fatalf("entry %d = %+v, want %+v", i, got[i], entries[i])
		}
	}
}

func TestLoadHintFileRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	entries := []hintEntry{{key: []byte("k1"), timestamp: 1, valueSize: 2, valuePos: 19}}
	if err := writeHintFile(dir, 0, entries); err != nil {
		t.Fatal(err)
	}

	if _, ok := loadHintFile(dir, 1, 100); ok {
		t.Fatal("missing hint file should be invalid")
	}
	if _, ok := loadHintFile(dir, 0, 20); ok {
		t.Fatal("value beyond data size should be invalid")
	}

	hintPath := hintFilePath(dir, 0)
	data, err := os.ReadFile(hintPath)
	if err != nil {
		t.Fatal(err)
	}

	corrupt := append([]byte(nil), data...)
	corrupt[len(corrupt)-1] ^= 0xff
	if err := os.WriteFile(hintPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadHintFile(dir, 0, 100); ok {
		t.Fatal("corrupt hint CRC should be invalid")
	}

	if err := writeHintFile(dir, 0, entries); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(hintPath, int64(len(data)-1)); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadHintFile(dir, 0, 100); ok {
		t.Fatal("truncated hint should be invalid")
	}

	if err := writeHintFile(dir, 0, []hintEntry{{key: []byte("k1"), timestamp: 1, valueSize: 2, valuePos: 5}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadHintFile(dir, 0, 100); ok {
		t.Fatal("value position inside the key should be invalid")
	}
}

// setupHintScenario creates two data files: k1 lands in the immutable file 0
// and k2 in the active file 1.
func setupHintScenario(t *testing.T) (string, Options) {
	t.Helper()
	dir := t.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 25, SyncWrites: true}
	db, err := Open(opts)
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
	ids, err := fileIDsFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) < 2 {
		t.Fatalf("expected rotation, got files %v", ids)
	}
	return dir, opts
}

func TestRecoveryUsesValidHint(t *testing.T) {
	dir, opts := setupHintScenario(t)
	if err := writeHintFile(dir, 0, []hintEntry{
		{key: []byte("k1"), timestamp: 1, valueSize: 2, valuePos: recordHeaderSize + 2},
	}); err != nil {
		t.Fatal(err)
	}

	// Corrupt the key of k1 in the immutable data file. A full scan would fail
	// with ErrCorrupted; a trusted hint must mask it.
	p0 := filepath.Join(dir, dataFileName(0))
	data, err := os.ReadFile(p0)
	if err != nil {
		t.Fatal(err)
	}
	data[recordHeaderSize] ^= 0xff
	if err := os.WriteFile(p0, data, 0o644); err != nil {
		t.Fatal(err)
	}

	db, err := Open(opts)
	if err != nil {
		t.Fatalf("Open with valid hint: %v", err)
	}
	defer db.Close()
	if got, err := db.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("k1 = %q, %v", got, err)
	}
	if got, err := db.Get([]byte("k2")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("k2 = %q, %v", got, err)
	}
}

func TestRecoveryWithoutHintFailsOnCorruptData(t *testing.T) {
	dir, opts := setupHintScenario(t)

	p0 := filepath.Join(dir, dataFileName(0))
	data, err := os.ReadFile(p0)
	if err != nil {
		t.Fatal(err)
	}
	data[recordHeaderSize] ^= 0xff
	if err := os.WriteFile(p0, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(opts); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("Open error = %v, want ErrCorrupted", err)
	}
}

func TestRecoveryFallsBackOnInvalidHint(t *testing.T) {
	dir, opts := setupHintScenario(t)
	if err := writeHintFile(dir, 0, []hintEntry{
		{key: []byte("k1"), timestamp: 1, valueSize: 2, valuePos: 0},
	}); err != nil {
		t.Fatal(err)
	}

	db, err := Open(opts)
	if err != nil {
		t.Fatalf("Open with invalid hint should fall back to scan: %v", err)
	}
	defer db.Close()
	if got, err := db.Get([]byte("k1")); err != nil || !bytes.Equal(got, []byte("v1")) {
		t.Fatalf("k1 = %q, %v", got, err)
	}
	if got, err := db.Get([]byte("k2")); err != nil || !bytes.Equal(got, []byte("v2")) {
		t.Fatalf("k2 = %q, %v", got, err)
	}
}
