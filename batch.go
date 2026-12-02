package bitcask

// batchValue is one pending value in a WriteBatch; deleted marks a tombstone.
type batchValue struct {
	value   []byte
	deleted bool
}

// WriteBatch groups multiple writes and makes them visible atomically. A batch
// is not safe for concurrent use. Crash atomicity is not guaranteed: the
// records are written with one pwrite, but a torn write can leave a prefix of
// the batch durable.
type WriteBatch struct {
	db      *DB
	ops     []recordSpec
	overlay map[string]batchValue
	closed  bool
}

// NewWriteBatch returns an empty batch bound to db.
func (db *DB) NewWriteBatch() *WriteBatch {
	return &WriteBatch{db: db, overlay: make(map[string]batchValue)}
}

// Put queues a write.
func (b *WriteBatch) Put(key, value []byte) error {
	if b.closed {
		return ErrBatchClosed
	}
	if len(key) == 0 {
		return ErrKeyIsEmpty
	}
	b.ops = append(b.ops, recordSpec{
		typ:   recordTypeNormal,
		key:   append([]byte(nil), key...),
		value: append([]byte(nil), value...),
		ts:    nowTimestamp(),
	})
	b.overlay[string(key)] = batchValue{value: append([]byte(nil), value...)}
	return nil
}

// Delete queues a tombstone. It returns ErrKeyNotFound if the key is absent
// from both the batch and the database.
func (b *WriteBatch) Delete(key []byte) error {
	if b.closed {
		return ErrBatchClosed
	}
	if len(key) == 0 {
		return ErrKeyIsEmpty
	}
	if _, err := b.Get(key); err != nil {
		return err
	}
	b.ops = append(b.ops, recordSpec{
		typ: recordTypeDelete,
		key: append([]byte(nil), key...),
		ts:  nowTimestamp(),
	})
	b.overlay[string(key)] = batchValue{deleted: true}
	return nil
}

// Get reads from the batch overlay first and falls back to the database.
func (b *WriteBatch) Get(key []byte) ([]byte, error) {
	if b.closed {
		return nil, ErrBatchClosed
	}
	if len(key) == 0 {
		return nil, ErrKeyIsEmpty
	}
	if v, ok := b.overlay[string(key)]; ok {
		if v.deleted {
			return nil, ErrKeyNotFound
		}
		return append([]byte(nil), v.value...), nil
	}
	return b.db.Get(key)
}

// Commit applies all queued writes. On error the batch stays open so the
// caller can retry or close it.
// Commit applies all queued writes. The database lock is held exclusively for
// the index updates, so readers observe the whole batch or none of it. On
// error the batch stays open so the caller can retry or close it.
func (b *WriteBatch) Commit() error {
	if b.closed {
		return ErrBatchClosed
	}
	b.db.mu.Lock()
	defer b.db.mu.Unlock()
	if b.db.closed {
		return ErrDBClosed
	}

	b.db.writeMu.Lock()
	defer b.db.writeMu.Unlock()
	if err := b.db.appendRecords(b.ops); err != nil {
		return err
	}
	b.closed = true
	b.ops = nil
	b.overlay = nil
	return nil
}

// Close discards all pending writes and marks the batch closed.
func (b *WriteBatch) Close() error {
	b.closed = true
	b.ops = nil
	b.overlay = nil
	return nil
}
