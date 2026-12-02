package bitcask

import "sort"

// Iterator walks the live keys of a DB in ascending order.
//
// An iterator captures a consistent snapshot of the keydir at creation and
// holds the database shared lock until Close: concurrent Put and Delete are
// allowed and do not affect the snapshot, while Merge install and Close block
// until the iterator is closed. Close iterators before closing the DB.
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
	// Close releases the snapshot and the database lock.
	Close()
}

type iterItem struct {
	key   string
	entry IndexEntry
}

type dbIterator struct {
	db     *DB
	items  []iterItem
	idx    int
	closed bool
}

// NewIterator returns an iterator over a point-in-time set of keys. Iterators
// created on a closed database are empty.
func (db *DB) NewIterator() Iterator {
	db.mu.RLock()
	it := &dbIterator{db: db}
	if db.closed {
		return it
	}

	it.items = make([]iterItem, 0, db.index.Len())
	db.index.Range(func(key string, entry IndexEntry) bool {
		it.items = append(it.items, iterItem{key: key, entry: entry})
		return true
	})
	if s, ok := db.index.(SortedIndex); !ok || !s.Sorted() {
		sort.Slice(it.items, func(i, j int) bool { return it.items[i].key < it.items[j].key })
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
	it.idx = sort.Search(len(it.items), func(i int) bool { return it.items[i].key >= string(key) })
}

func (it *dbIterator) Next() {
	if it.closed {
		return
	}
	it.idx++
}

func (it *dbIterator) Valid() bool {
	return !it.closed && it.idx >= 0 && it.idx < len(it.items)
}

func (it *dbIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	return []byte(it.items[it.idx].key)
}

func (it *dbIterator) Value() ([]byte, error) {
	if !it.Valid() {
		return nil, ErrInvalidIterator
	}
	return it.db.readValue(it.items[it.idx].entry)
}

func (it *dbIterator) Close() {
	if it.closed {
		return
	}
	it.closed = true
	it.db.mu.RUnlock()
	it.db = nil
	it.items = nil
}
