package keydir

import (
	"fmt"
	"math/rand"
	"testing"
)

func benchFactories() []indexFactory {
	return []indexFactory{
		{name: "sharded", new: func() Index { return NewShardedIndex(16) }},
		{name: "ART", new: func() Index { return NewART() }},
		{name: "BTree", new: func() Index { return NewBTree() }},
	}
}

const benchKeys = 100_000

func seedIndex(ix Index) [][]byte {
	keys := make([][]byte, benchKeys)
	e := Entry{FileID: 1, ValueSize: 256, ValuePos: 1024, Timestamp: 1}
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("key-%08d", i))
		ix.Set(keys[i], e)
	}
	return keys
}

func BenchmarkIndexGet(b *testing.B) {
	for _, f := range benchFactories() {
		b.Run(f.name, func(b *testing.B) {
			ix := f.new()
			keys := seedIndex(ix)
			rng := rand.New(rand.NewSource(1))

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := ix.Get(keys[rng.Intn(len(keys))]); !ok {
					b.Fatal("missing key")
				}
			}
		})
	}
}

func BenchmarkIndexSet(b *testing.B) {
	for _, f := range benchFactories() {
		b.Run(f.name, func(b *testing.B) {
			ix := f.new()
			keys := seedIndex(ix)
			e := Entry{FileID: 2, ValueSize: 256, ValuePos: 2048, Timestamp: 2}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ix.Set(keys[i%len(keys)], e)
			}
		})
	}
}

func BenchmarkIndexRange(b *testing.B) {
	for _, f := range benchFactories() {
		b.Run(f.name, func(b *testing.B) {
			ix := f.new()
			seedIndex(ix)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				n := 0
				ix.Range(func(string, Entry) bool {
					n++
					return true
				})
				if n != benchKeys {
					b.Fatalf("visited %d keys", n)
				}
			}
		})
	}
}
