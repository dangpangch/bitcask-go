package bitcask

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func openBenchDB(b *testing.B, opts Options) (*DB, func()) {
	b.Helper()
	db, err := Open(opts)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	return db, func() { _ = db.Close() }
}

func BenchmarkPut(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	key := []byte("benchmark-key")
	value := bytes.Repeat([]byte("v"), 128)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := db.Put(key, value); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGet(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	key := []byte("benchmark-key")
	if err := db.Put(key, bytes.Repeat([]byte("v"), 128)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.Get(key); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetRandom(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	const n = 10000
	keys := make([][]byte, n)
	value := bytes.Repeat([]byte("v"), 128)
	for i := 0; i < n; i++ {
		keys[i] = []byte(fmt.Sprintf("key-%08d", i))
		if err := db.Put(keys[i], value); err != nil {
			b.Fatal(err)
		}
	}
	rng := rand.New(rand.NewSource(1))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.Get(keys[rng.Intn(n)]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetParallel(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	const n = 10000
	keys := make([][]byte, n)
	for i := 0; i < n; i++ {
		keys[i] = []byte(fmt.Sprintf("key-%08d", i))
		if err := db.Put(keys[i], bytes.Repeat([]byte("v"), 128)); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		rng := rand.New(rand.NewSource(1))
		for pb.Next() {
			if _, err := db.Get(keys[rng.Intn(n)]); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkMixedReadWrite(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	const n = 10000
	keys := make([][]byte, n)
	value := bytes.Repeat([]byte("v"), 32)
	for i := 0; i < n; i++ {
		keys[i] = []byte(fmt.Sprintf("key-%08d", i))
		if err := db.Put(keys[i], value); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		rng := rand.New(rand.NewSource(1))
		for pb.Next() {
			k := keys[rng.Intn(n)]
			if rng.Intn(100) < 20 {
				if err := db.Put(k, value); err != nil {
					b.Fatal(err)
				}
				continue
			}
			if _, err := db.Get(k); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkBatchPut(b *testing.B) {
	db, cleanup := openBenchDB(b, Options{DirPath: b.TempDir()})
	defer cleanup()

	value := bytes.Repeat([]byte("v"), 128)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		batch := db.NewWriteBatch()
		for j := 0; j < 100; j++ {
			key := []byte(fmt.Sprintf("batch-%d-%d", i, j))
			if err := batch.Put(key, value); err != nil {
				b.Fatal(err)
			}
		}
		if err := batch.Commit(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMergeAndReopen(b *testing.B) {
	dir := b.TempDir()
	opts := Options{DirPath: dir, DataFileSize: 64 * 1024}
	db, err := Open(opts)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	value := bytes.Repeat([]byte("v"), 128)
	for round := 0; round < 3; round++ {
		for i := 0; i < 5000; i++ {
			key := []byte(fmt.Sprintf("key-%08d", i))
			if err := db.Put(key, value); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := db.Close(); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		opened, err := Open(opts)
		if err != nil {
			b.Fatalf("reopen: %v", err)
		}
		if err := opened.Merge(); err != nil {
			b.Fatalf("Merge: %v", err)
		}
		if err := opened.Close(); err != nil {
			b.Fatalf("Close: %v", err)
		}
	}
}
