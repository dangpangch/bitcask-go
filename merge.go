package bitcask

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	mergeDirName          = "merge"
	mergeFinishedFileName = "MERGE_FINISHED"
)

type mergeResult struct {
	ids  []uint32
	keys map[string]indexEntry
}

// Merge compacts every data file except the active one. The active file is
// never rewritten, and concurrent writes keep appending to it.
func (db *DB) Merge() error {
	db.mergeMu.Lock()
	defer db.mergeMu.Unlock()

	db.mu.RLock()
	if db.closed {
		db.mu.RUnlock()
		return ErrDBClosed
	}
	activeID := db.active.id
	db.mu.RUnlock()

	ids, err := fileIDsFromDir(db.opts.DirPath)
	if err != nil {
		return err
	}
	old := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if id < activeID {
			old = append(old, id)
		}
	}
	if len(old) == 0 {
		return nil
	}

	res, err := db.stageMerge(old)
	if err != nil {
		_ = os.RemoveAll(filepath.Join(db.opts.DirPath, mergeDirName))
		return err
	}
	return db.installMerge(res)
}

func (db *DB) stageMerge(ids []uint32) (*mergeResult, error) {
	mergeDir := filepath.Join(db.opts.DirPath, mergeDirName)
	if err := os.RemoveAll(mergeDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(mergeDir, 0o755); err != nil {
		return nil, err
	}

	res := &mergeResult{ids: ids, keys: make(map[string]indexEntry)}
	for _, id := range ids {
		if err := db.stageDataFile(mergeDir, id, res); err != nil {
			return nil, err
		}
	}

	if err := syncDir(mergeDir); err != nil {
		return nil, err
	}
	marker := filepath.Join(mergeDir, mergeFinishedFileName)
	f, err := os.Create(marker)
	if err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := syncDir(mergeDir); err != nil {
		return nil, err
	}
	return res, nil
}

// stageDataFile copies the live records of one immutable data file into the
// merge directory and writes its hint file.
func (db *DB) stageDataFile(mergeDir string, id uint32, res *mergeResult) error {
	src, err := os.Open(dataFilePath(db.opts.DirPath, id))
	if err != nil {
		return err
	}
	defer src.Close()

	fi, err := src.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()

	outPath := filepath.Join(mergeDir, dataFileName(id))
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = out.Close()
		}
	}()

	bw := bufio.NewWriterSize(out, 256*1024)
	entries := make([]hintEntry, 0, 64)
	br := bufio.NewReaderSize(src, 64*1024)
	header := make([]byte, recordHeaderSize)
	var offset, newOffset int64

	corrupt := func(format string, args ...any) error {
		return fmt.Errorf("%w: file %s offset %d: %s", ErrCorrupted, dataFileName(id), offset, fmt.Sprintf(format, args...))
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

		if h.typ == recordTypeNormal {
			key := body[:h.keySize]
			if db.isLiveRecord(id, offset, h, key) {
				if _, err := bw.Write(header); err != nil {
					return err
				}
				if _, err := bw.Write(body); err != nil {
					return err
				}
				valuePos := newOffset + recordHeaderSize + int64(h.keySize)
				entries = append(entries, hintEntry{
					key:       append([]byte(nil), key...),
					timestamp: h.timestamp,
					valueSize: h.valueSize,
					valuePos:  valuePos,
				})
				res.keys[string(key)] = indexEntry{
					fileID:    id,
					valueSize: h.valueSize,
					valuePos:  valuePos,
					timestamp: h.timestamp,
				}
				newOffset += recSize
			}
		}
		offset += recSize
	}

	if err := bw.Flush(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	closed = true

	return writeHintFile(mergeDir, id, entries)
}

func (db *DB) isLiveRecord(id uint32, offset int64, h recordHeader, key []byte) bool {
	db.mu.RLock()
	e, ok := db.keydir[string(key)]
	db.mu.RUnlock()
	return ok && e.fileID == id && e.valuePos == offset+recordHeaderSize+int64(h.keySize)
}

func (db *DB) installMerge(res *mergeResult) error {
	mergeDir := filepath.Join(db.opts.DirPath, mergeDirName)

	db.mu.Lock()
	if db.closed {
		db.mu.Unlock()
		return ErrDBClosed
	}
	fail := func(err error) error {
		// The on-disk marker stays in place; the next Open finishes the install.
		_ = db.closeLocked()
		db.mu.Unlock()
		return err
	}

	merged := make(map[uint32]struct{}, len(res.ids))
	for _, id := range res.ids {
		merged[id] = struct{}{}
	}

	for _, id := range res.ids {
		for _, name := range []string{hintFileName(id), dataFileName(id)} {
			src := filepath.Join(mergeDir, name)
			if _, err := os.Stat(src); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return fail(err)
			}
			if err := os.Rename(src, filepath.Join(db.opts.DirPath, name)); err != nil {
				return fail(err)
			}
		}
	}
	if err := syncDir(db.opts.DirPath); err != nil {
		return fail(err)
	}

	for key, e := range db.keydir {
		if _, ok := merged[e.fileID]; !ok {
			continue
		}
		ne, ok := res.keys[key]
		if !ok {
			return fail(fmt.Errorf("%w: keydir entry %q points at merged file %d without a staged copy", ErrCorrupted, key, e.fileID))
		}
		db.keydir[key] = ne
	}
	for id := range merged {
		db.fdCache.discard(id)
	}

	if err := os.RemoveAll(mergeDir); err != nil {
		return fail(err)
	}
	db.mu.Unlock()
	return nil
}

// recoverMergeDir completes a committed merge or discards an uncommitted one.
// It runs before the keydir is rebuilt, so a partially installed merge is
// never served.
func (db *DB) recoverMergeDir() error {
	mergeDir := filepath.Join(db.opts.DirPath, mergeDirName)
	if _, err := os.Stat(mergeDir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	marker := filepath.Join(mergeDir, mergeFinishedFileName)
	if _, err := os.Stat(marker); err != nil {
		if os.IsNotExist(err) {
			return os.RemoveAll(mergeDir)
		}
		return err
	}

	entries, err := os.ReadDir(mergeDir)
	if err != nil {
		return err
	}
	var ids []uint32
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if id, ok := parseFileID(e.Name(), dataFileSuffix); ok {
			ids = append(ids, id)
		}
	}
	sortUint32(ids)

	for _, id := range ids {
		for _, name := range []string{hintFileName(id), dataFileName(id)} {
			src := filepath.Join(mergeDir, name)
			if _, err := os.Stat(src); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if err := os.Rename(src, filepath.Join(db.opts.DirPath, name)); err != nil {
				return err
			}
		}
	}
	if err := syncDir(db.opts.DirPath); err != nil {
		return err
	}
	if err := os.RemoveAll(mergeDir); err != nil {
		return err
	}
	return syncDir(db.opts.DirPath)
}
