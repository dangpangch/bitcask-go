// Command perf-latency measures bitcask throughput and latency percentiles on
// the filesystem of your choice. It is the probe behind docs/PERF.md sections
// 2-4.
//
// Run it against a tmpfs for pure engine numbers, or against a real disk to
// include page-cache writeback in the tails:
//
//	go run ./cmd/perf-latency -dir /tmp
//	go run ./cmd/perf-latency -dir /mnt/nvme/scratch -keys 100000 -value 256
package main

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"sync"
	"sync/atomic"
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

func report(label string, ds []time.Duration) {
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	var total time.Duration
	for _, d := range ds {
		total += d
	}
	fmt.Printf("%-34s mean %7.0f ns  p50 %7.0f  p90 %7.0f  p99 %7.0f  p999 %7.0f  max %8.0f\n",
		label,
		float64((total / time.Duration(len(ds))).Nanoseconds()),
		float64(pct(ds, 0.50).Nanoseconds()),
		float64(pct(ds, 0.90).Nanoseconds()),
		float64(pct(ds, 0.99).Nanoseconds()),
		float64(pct(ds, 0.999).Nanoseconds()),
		float64(pct(ds, 1.0).Nanoseconds()))
}

func dirBytes(d string) int64 {
	entries, err := os.ReadDir(d)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil {
			n += info.Size()
		}
	}
	return n
}

func main() {
	var (
		baseDir = flag.String("dir", "", "parent directory for the test database (default: a temp dir)")
		keys    = flag.Int("keys", 200_000, "number of keys to fill")
		valueSz = flag.Int("value", 512, "value size in bytes")
		ops     = flag.Int("ops", 200_000, "number of measured get/put operations")
		workers = flag.Int("goroutines", 8, "goroutines for the parallel mixed test")
	)
	flag.Parse()

	parent := *baseDir
	if parent == "" {
		parent = os.TempDir()
	}
	d, err := os.MkdirTemp(parent, "bitcask-perf-latency-*")
	must(err)
	defer os.RemoveAll(d)

	value := bytes.Repeat([]byte("v"), *valueSz)
	db, err := bitcask.Open(bitcask.Options{DirPath: d, DataFileSize: 32 << 20})
	must(err)

	start := time.Now()
	for i := 0; i < *keys; i++ {
		must(db.Put(key(i), value))
	}
	fillDur := time.Since(start)
	fmt.Printf("fill: %d keys x %d B in %.0f ms -> %.2f µs/put, %.0f puts/s, disk %.1f MB\n",
		*keys, *valueSz, float64(fillDur.Microseconds())/1000,
		float64(fillDur.Nanoseconds())/float64(*keys)/1000,
		float64(*keys)/fillDur.Seconds(), float64(dirBytes(d))/(1<<20))

	rng := rand.New(rand.NewSource(1))
	order := rng.Perm(*keys)

	gets := make([]time.Duration, *ops)
	start = time.Now()
	for i := 0; i < *ops; i++ {
		t0 := time.Now()
		_, err := db.Get(key(order[i%len(order)]))
		gets[i] = time.Since(t0)
		must(err)
	}
	getDur := time.Since(start)
	report(fmt.Sprintf("Get (random, %d keys)", *keys), gets)
	fmt.Printf("%-34s %.0f ops/s\n", "Get throughput", float64(*ops)/getDur.Seconds())

	puts := make([]time.Duration, *ops)
	start = time.Now()
	for i := 0; i < *ops; i++ {
		t0 := time.Now()
		must(db.Put(key(order[i%len(order)]), value))
		puts[i] = time.Since(t0)
	}
	putDur := time.Since(start)
	report("Put (random overwrite)", puts)
	fmt.Printf("%-34s %.0f ops/s, disk after overwrites %.1f MB (%.1fx live)\n",
		"Put throughput", float64(*ops)/putDur.Seconds(),
		float64(dirBytes(d))/(1<<20),
		float64(dirBytes(d))/float64(*keys*(17+12+*valueSz)))

	itStart := time.Now()
	it := db.NewIterator()
	scanned := 0
	for it.Rewind(); it.Valid(); it.Next() {
		if _, err := it.Value(); err != nil {
			panic(err)
		}
		scanned++
	}
	it.Close()
	scanDur := time.Since(itStart)
	fmt.Printf("%-34s %.0f keys/s (%.0f ns/key, %d keys)\n",
		"Iterator scan with values", float64(scanned)/scanDur.Seconds(),
		float64(scanDur.Nanoseconds())/float64(scanned), scanned)

	before := dirBytes(d)
	mergeStart := time.Now()
	must(db.Merge())
	mergeDur := time.Since(mergeStart)
	fmt.Printf("%-34s %.0f ms, disk %.1f -> %.1f MB (%.2fx)\n",
		"Merge", float64(mergeDur.Microseconds())/1000,
		float64(before)/(1<<20), float64(dirBytes(d))/(1<<20),
		float64(dirBytes(d))/float64(before))

	must(db.Close())
	reopenStart := time.Now()
	db, err = bitcask.Open(bitcask.Options{DirPath: d, DataFileSize: 32 << 20})
	must(err)
	reopen := time.Since(reopenStart)
	fmt.Printf("%-34s %.0f ms for %d keys (%.0f ns/key)\n",
		"Reopen (hint-accelerated)", float64(reopen.Microseconds())/1000,
		*keys, float64(reopen.Nanoseconds())/float64(*keys))
	must(db.Close())

	// Keydir variants: same engine, different index implementation.
	variants := []struct {
		name string
		idx  func() bitcask.Index
	}{
		{"hash(16)", func() bitcask.Index { return bitcask.NewShardedIndex(16) }},
		{"ART", func() bitcask.Index { return bitcask.NewART() }},
		{"BTree", func() bitcask.Index { return bitcask.NewBTree() }},
	}
	for _, v := range variants {
		vd, err := os.MkdirTemp(parent, "bitcask-perf-index-*")
		must(err)
		vdb, err := bitcask.Open(bitcask.Options{DirPath: vd, Index: v.idx()})
		must(err)

		vvalue := bytes.Repeat([]byte("v"), 64)
		start = time.Now()
		for i := 0; i < 100_000; i++ {
			must(vdb.Put(key(i), vvalue))
		}
		fill := time.Since(start)
		start = time.Now()
		for i := 0; i < 100_000; i++ {
			if _, err := vdb.Get(key(i)); err != nil {
				panic(err)
			}
		}
		get := time.Since(start)
		must(vdb.Close())
		must(os.RemoveAll(vd))
		fmt.Printf("%-34s put %6.0f ns  get %6.0f ns\n", "engine with keydir "+v.name,
			float64(fill.Nanoseconds())/100_000, float64(get.Nanoseconds())/100_000)
	}

	// Parallel mixed workload with the default keydir.
	pd, err := os.MkdirTemp(parent, "bitcask-perf-mixed-*")
	must(err)
	defer os.RemoveAll(pd)
	db3, err := bitcask.Open(bitcask.Options{DirPath: pd, DataFileSize: 64 << 20})
	must(err)
	small := bytes.Repeat([]byte("v"), 32)
	for i := 0; i < 10_000; i++ {
		must(db3.Put(key(i), small))
	}

	const totalOps = 400_000
	var done atomic.Int64
	var wg sync.WaitGroup
	start = time.Now()
	for g := 0; g < *workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(g)))
			for {
				if done.Add(1) > totalOps {
					return
				}
				k := key(r.Intn(10_000))
				if r.Intn(100) < 20 {
					must(db3.Put(k, small))
				} else if _, err := db3.Get(k); err != nil {
					panic(err)
				}
			}
		}(g)
	}
	wg.Wait()
	mixedDur := time.Since(start)
	fmt.Printf("%-34s %.0f ops/s (80%% read / 20%% write)\n",
		fmt.Sprintf("Parallel mixed, %d goroutines", *workers), float64(totalOps)/mixedDur.Seconds())
	must(db3.Close())
}
