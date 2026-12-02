// Command perf-disk measures the durability cost of bitcask: fsync latency,
// batched fsync and reopen-from-disk time. It is the probe behind docs/PERF.md
// section 5.
//
// Point -dir at a real filesystem. On tmpfs fsync is nearly free and the
// numbers mean nothing:
//
//	go run ./cmd/perf-disk -dir /mnt/nvme/scratch
package main

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"time"

	bitcask "github.com/dangpangch/bitcask-go"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func key(i int) []byte { return []byte(fmt.Sprintf("key-%08d", i)) }

func pct(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	return ds[int(float64(len(ds)-1)*p)]
}

func stats(ds []time.Duration) (mean, p50, p99, p999 time.Duration) {
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	var total time.Duration
	for _, d := range ds {
		total += d
	}
	return total / time.Duration(len(ds)), pct(ds, 0.5), pct(ds, 0.99), pct(ds, 0.999)
}

func main() {
	var (
		baseDir = flag.String("dir", "", "parent directory on a real filesystem (default: a temp dir)")
		keys    = flag.Int("keys", 20_000, "keys for the non-sync workload")
		syncOps = flag.Int("sync-ops", 3_000, "single-key fsync writes")
		valueSz = flag.Int("value", 256, "value size in bytes")
	)
	flag.Parse()

	parent := *baseDir
	if parent == "" {
		parent = os.TempDir()
		fmt.Fprintln(os.Stderr, "warning: -dir not set; if this is tmpfs the fsync numbers are meaningless")
	}
	base, err := os.MkdirTemp(parent, "bitcask-perf-disk-*")
	must(err)
	defer os.RemoveAll(base)

	value := bytes.Repeat([]byte("v"), *valueSz)

	// A. default writes: page cache only.
	d1 := base + "/nofsync"
	db, err := bitcask.Open(bitcask.Options{DirPath: d1})
	must(err)
	ds := make([]time.Duration, *keys)
	start := time.Now()
	for i := 0; i < *keys; i++ {
		t0 := time.Now()
		must(db.Put(key(i), value))
		ds[i] = time.Since(t0)
	}
	dur := time.Since(start)
	mean, p50, p99, p999 := stats(ds)
	fmt.Printf("%-40s mean %7.0f ns  p50 %7.0f  p99 %8.0f  p999 %9.0f  %8.0f puts/s\n",
		"Put, SyncWrites=false", float64(mean.Nanoseconds()), float64(p50.Nanoseconds()),
		float64(p99.Nanoseconds()), float64(p999.Nanoseconds()), float64(*keys)/dur.Seconds())

	gets := make([]time.Duration, *keys)
	getStart := time.Now()
	for i, idx := range rand.New(rand.NewSource(1)).Perm(*keys) {
		t0 := time.Now()
		_, err := db.Get(key(idx))
		gets[i] = time.Since(t0)
		must(err)
	}
	getDur := time.Since(getStart)
	mean, p50, p99, p999 = stats(gets)
	fmt.Printf("%-40s mean %7.0f ns  p50 %7.0f  p99 %8.0f  p999 %9.0f  %8.0f gets/s\n",
		"Get, random", float64(mean.Nanoseconds()), float64(p50.Nanoseconds()),
		float64(p99.Nanoseconds()), float64(p999.Nanoseconds()), float64(*keys)/getDur.Seconds())
	must(db.Close())

	// B. one fsync per write.
	d2 := base + "/sync"
	db, err = bitcask.Open(bitcask.Options{DirPath: d2, SyncWrites: true})
	must(err)
	sds := make([]time.Duration, *syncOps)
	start = time.Now()
	for i := 0; i < *syncOps; i++ {
		t0 := time.Now()
		must(db.Put(key(i), value))
		sds[i] = time.Since(t0)
	}
	dur = time.Since(start)
	mean, p50, p99, p999 = stats(sds)
	fmt.Printf("%-40s mean %7.0f ns  p50 %7.0f  p99 %8.0f  p999 %9.0f  %8.0f puts/s\n",
		"Put, SyncWrites=true (one fsync)", float64(mean.Nanoseconds()), float64(p50.Nanoseconds()),
		float64(p99.Nanoseconds()), float64(p999.Nanoseconds()), float64(*syncOps)/dur.Seconds())
	must(db.Close())

	// C. one fsync per 100-key batch.
	d3 := base + "/batch"
	db, err = bitcask.Open(bitcask.Options{DirPath: d3, SyncWrites: true})
	must(err)
	const batches = 200
	start = time.Now()
	for b := 0; b < batches; b++ {
		wb := db.NewWriteBatch()
		for j := 0; j < 100; j++ {
			must(wb.Put(key(b*100+j), value))
		}
		must(wb.Commit())
	}
	dur = time.Since(start)
	fmt.Printf("%-40s %8.2f ms/batch  %8.0f keys/s\n",
		"Batch of 100, SyncWrites=true",
		float64(dur.Microseconds())/1000/float64(batches), float64(batches*100)/dur.Seconds())
	must(db.Close())

	// D. reopen from disk without hint files (full scan).
	start = time.Now()
	db, err = bitcask.Open(bitcask.Options{DirPath: d1})
	must(err)
	reopen := time.Since(start)
	must(db.Close())
	fmt.Printf("%-40s %.0f ms for %d keys\n", "Reopen (no hints, full scan)",
		float64(reopen.Microseconds())/1000, *keys)
}
