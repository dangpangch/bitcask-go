package bitcask

import "sort"

// Iterator walks the live keys of a DB in ascending order.
//
// An iterator holds the database read lock from creation until Close, so
// writes and merges block meanwhile. Do not write to the same DB from the
// goroutine that owns an open iterator, and close iterators before Close.
type Iterator interface {
	// Rewind moves the iterator to the first key.
	Rewind()
	// Seek moves the iterator to the first key greater than or equal to key.
	Seek(key []byte)
	// Next advances to the next key.
	Next()
	// Valid reports whether the iterator points at a key.
	Valid() bool
	// Key returns a copy of the current key, or nil when invalid.
	Key() []byte
	// Value returns a copy of the current value.
	Value() ([]byte, error)
	// Close releases the snapshot and the database read lock.
	Close()
}

type dbIterator struct {
	db      *DB
	keys    []string
	entries []indexEntry
	idx     int
	closed  bool
}

// NewIterator returns an iterator over a point-in-time set of keys. Iterators
// created on a closed database are empty.
func (db *DB) NewIterator() Iterator {
	db.mu.RLock()
	it := &dbIterator{db: db}
	if db.closed {
		return it
	}
	it.keys = make([]string, 0, len(db.keydir))
	for k := range db.keydir {
		it.keys = append(it.keys, k)
	}
	sort.Strings(it.keys)
	it.entries = make([]indexEntry, len(it.keys))
	for i, k := range it.keys {
		it.entries[i] = db.keydir[k]
	}
	return it
}

func (it *dbIterator) Rewind() {
	if it.closed {
		return
	}
	it.idx = 0
}

func (it *dbIterator) Seek(key []byte) {
	if it.closed {
		return
	}
	it.idx = sort.SearchStrings(it.keys, string(key))
}

func (it *dbIterator) Next() {
	if it.closed {
		return
	}
	it.idx++
}

func (it *dbIterator) Valid() bool {
	return !it.closed && it.idx >= 0 && it.idx < len(it.keys)
}

func (it *dbIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	key := it.keys[it.idx]
	return []byte(key)
}

func (it *dbIterator) Value() ([]byte, error) {
	if !it.Valid() {
		return nil, ErrInvalidIterator
	}
	return it.db.readValue(it.entries[it.idx])
}

func (it *dbIterator) Close() {
	if it.closed {
		return
	}
	it.closed = true
	it.db.mu.RUnlock()
	it.db = nil
	it.keys = nil
	it.entries = nil
}
