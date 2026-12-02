package bitcask

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DB is a Bitcask database instance. A directory holds exactly one DB.
//
// Lock order: mergeMu → mu → writeMu → index shard → fdCache.
//   - mu is the structural barrier: Merge install and Close take it
//     exclusively, while point operations hold it shared for their duration.
//     A Get therefore pins the data files it reads until its pread returns.
//   - writeMu serializes appends and rotation; the append log is single-writer.
//   - the index has its own per-shard locks, so point reads only exclude
//     writers that touch the same shard.
type DB struct {
	opts     Options
	mu       sync.RWMutex
	writeMu  sync.Mutex
	index    Index
	active   *dataFile
	fdCache  *fdCache
	lockFile *os.File
	mergeMu  sync.Mutex
	closed   bool
}

// Open opens or creates the database directory named by options.DirPath.
func Open(options Options) (*DB, error) {
	opts, err := options.normalize()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.DirPath, 0o755); err != nil {
		return nil, err
	}

	lockPath := filepath.Join(opts.DirPath, lockFileName)
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(lf); err != nil {
		_ = lf.Close()
		return nil, err
	}

	index := opts.Index
	if index == nil {
		index = NewShardedIndex(DefaultShardCount)
	}
	db := &DB{
		opts:     opts,
		index:    index,
		fdCache:  newFdCache(opts.DirPath, opts.FdCacheSize),
		lockFile: lf,
	}
	if err := db.recover(); err != nil {
		_ = db.closeLocked()
		return nil, err
	}
	return db, nil
}

func (db *DB) recover() error {
	if err := db.recoverMergeDir(); err != nil {
		return err
	}
	ids, err := fileIDsFromDir(db.opts.DirPath)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		if err := db.createInitialDataFile(); err != nil {
			return err
		}
		ids = []uint32{0}
	}

	activeID := ids[len(ids)-1]
	for _, id := range ids {
		if id != activeID && db.tryLoadHint(id) {
			continue
		}
		if _, err := db.loadDataFile(id, id == activeID); err != nil {
			return err
		}
	}

	active, err := openDataFile(db.opts.DirPath, activeID)
	if err != nil {
		return err
	}
	db.active = active
	return nil
}

func (db *DB) createInitialDataFile() error {
	f, err := openDataFile(db.opts.DirPath, 0)
	if err != nil {
		return err
	}
	if err := f.sync(); err != nil {
		_ = f.close()
		return err
	}
	if err := f.close(); err != nil {
		return err
	}
	return syncDir(db.opts.DirPath)
}

// loadDataFile replays one data file into the keydir. When truncateTail is set
// (the active file) an incomplete tail record is truncated instead of failing
// the open; any other corruption is reported as ErrCorrupted.
func (db *DB) loadDataFile(id uint32, truncateTail bool) (int64, error) {
	path := dataFilePath(db.opts.DirPath, id)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := fi.Size()

	br := bufio.NewReaderSize(f, 64*1024)
	header := make([]byte, recordHeaderSize)
	var offset, validEnd int64

	corrupt := func(format string, args ...any) (int64, error) {
		if truncateTail {
			if err := f.Truncate(validEnd); err != nil {
				return 0, err
			}
			if err := f.Sync(); err != nil {
				return 0, err
			}
			return validEnd, nil
		}
		return 0, fmt.Errorf("%w: file %s offset %d: %s", ErrCorrupted, dataFileName(id), offset, fmt.Sprintf(format, args...))
	}

	for offset < size {
		if size-offset < recordHeaderSize {
			return corrupt("incomplete record header")
		}
		if _, err := io.ReadFull(br, header); err != nil {
			return corrupt("read header: %v", err)
		}
		h, err := decodeRecordHeader(header)
		if err != nil {
			return corrupt("%v", err)
		}
		recSize := int64(recordHeaderSize) + h.bodySize()
		if recSize > size-offset {
			return corrupt("record body exceeds file size")
		}
		body := make([]byte, h.bodySize())
		if _, err := io.ReadFull(br, body); err != nil {
			return corrupt("read body: %v", err)
		}
		if !verifyRecordCRC(h, body) {
			return corrupt("crc mismatch")
		}

		key := body[:h.keySize]
		if h.typ == recordTypeDelete {
			db.index.Delete(key)
		} else {
			db.index.Set(key, IndexEntry{
				FileID:    id,
				ValueSize: h.valueSize,
				ValuePos:  offset + recordHeaderSize + int64(h.keySize),
				Timestamp: h.timestamp,
			})
		}
		offset += recSize
		validEnd = offset
	}
	return validEnd, nil
}

type recordSpec struct {
	typ   recordType
	key   []byte
	value []byte
	ts    uint32
}

type pendingUpdate struct {
	key    []byte
	entry  IndexEntry
	delete bool
}

func nowTimestamp() uint32 {
	return uint32(time.Now().Unix())
}

// appendRecords writes all records with a single pwrite and only then updates
// the keydir, so readers never observe a partial write. Callers must hold
// writeMu, so appends always land at the end of the active file.
func (db *DB) appendRecords(records []recordSpec) error {
	if len(records) == 0 {
		return nil
	}
	var total int64
	for _, r := range records {
		if len(r.key) == 0 {
			return ErrKeyIsEmpty
		}
		if r.typ != recordTypeNormal && r.typ != recordTypeDelete {
			return fmt.Errorf("%w: unknown record type %d", ErrCorrupted, r.typ)
		}
		total += int64(recordHeaderSize + len(r.key) + len(r.value))
	}
	if err := db.maybeRotate(total); err != nil {
		return err
	}

	offset := db.active.writeOffset
	buf := make([]byte, 0, total)
	updates := make([]pendingUpdate, 0, len(records))
	for _, r := range records {
		rec, err := encodeRecord(r.typ, r.key, r.value, r.ts)
		if err != nil {
			return err
		}
		if r.typ == recordTypeDelete {
			updates = append(updates, pendingUpdate{key: r.key, delete: true})
		} else {
			updates = append(updates, pendingUpdate{
				key: r.key,
				entry: IndexEntry{
					FileID:    db.active.id,
					ValueSize: uint32(len(r.value)),
					ValuePos:  offset + recordHeaderSize + int64(len(r.key)),
					Timestamp: r.ts,
				},
			})
		}
		offset += int64(len(rec))
		buf = append(buf, rec...)
	}

	if err := db.active.write(buf); err != nil {
		return err
	}
	if db.opts.SyncWrites {
		if err := db.active.sync(); err != nil {
			return err
		}
	}
	for _, u := range updates {
		if u.delete {
			db.index.Delete(u.key)
			continue
		}
		db.index.Set(u.key, u.entry)
	}
	return nil
}

func (db *DB) maybeRotate(n int64) error {
	if db.active.writeOffset == 0 {
		return nil
	}
	if db.active.writeOffset+n <= db.opts.DataFileSize {
		return nil
	}
	if err := db.active.sync(); err != nil {
		return err
	}
	nextID := db.active.id + 1
	if err := db.active.close(); err != nil {
		return err
	}
	df, err := openDataFile(db.opts.DirPath, nextID)
	if err != nil {
		// Keep the database usable by reopening the previous active file.
		if prev, rerr := openDataFile(db.opts.DirPath, nextID-1); rerr == nil {
			db.active = prev
		}
		return err
	}
	if err := syncDir(db.opts.DirPath); err != nil {
		_ = df.close()
		return err
	}
	db.active = df
	return nil
}

// Put stores value under key. The key must not be empty; the value may be empty.
func (db *DB) Put(key, value []byte) error {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return ErrDBClosed
	}
	if len(key) == 0 {
		return ErrKeyIsEmpty
	}

	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	return db.appendRecords([]recordSpec{{typ: recordTypeNormal, key: key, value: value, ts: nowTimestamp()}})
}

// Get returns a copy of the value stored under key.
func (db *DB) Get(key []byte) ([]byte, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, ErrDBClosed
	}
	if len(key) == 0 {
		return nil, ErrKeyIsEmpty
	}
	e, ok := db.index.Get(key)
	if !ok {
		return nil, ErrKeyNotFound
	}
	return db.readValue(e)
}

func (db *DB) readValue(e IndexEntry) ([]byte, error) {
	f, release, err := db.fdCache.acquire(e.FileID)
	if err != nil {
		return nil, err
	}
	defer release()

	buf := make([]byte, e.ValueSize)
	if _, err := f.ReadAt(buf, e.ValuePos); err != nil {
		return nil, fmt.Errorf("%w: file %s offset %d: %v", ErrCorrupted, dataFileName(e.FileID), e.ValuePos, err)
	}
	return buf, nil
}

// Delete removes key by appending a tombstone record.
func (db *DB) Delete(key []byte) error {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return ErrDBClosed
	}
	if len(key) == 0 {
		return ErrKeyIsEmpty
	}

	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	if _, ok := db.index.Get(key); !ok {
		return ErrKeyNotFound
	}
	return db.appendRecords([]recordSpec{{typ: recordTypeDelete, key: key, ts: nowTimestamp()}})
}

// Sync fsyncs the active data file.
func (db *DB) Sync() error {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return ErrDBClosed
	}

	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	return db.active.sync()
}

// Close flushes and closes the database. It is safe to call more than once.
func (db *DB) Close() error {
	db.mergeMu.Lock()
	defer db.mergeMu.Unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.closeLocked()
}

func (db *DB) closeLocked() error {
	if db.closed {
		return nil
	}
	db.closed = true

	var errs []error
	if db.active != nil {
		errs = append(errs, db.active.sync(), db.active.close())
		db.active = nil
	}
	if db.fdCache != nil {
		errs = append(errs, db.fdCache.closeAll())
	}
	if db.lockFile != nil {
		errs = append(errs, unlockFile(db.lockFile), db.lockFile.Close())
		db.lockFile = nil
	}
	return errors.Join(errs...)
}
