package bitcask

import (
	"container/list"
	"os"
	"sync"
)

type cachedFile struct {
	id        uint32
	file      *os.File
	refs      int
	elem      *list.Element
	discarded bool
}

// fdCache keeps a bounded set of read-only data file handles. Handles in use
// are never evicted; a discarded handle is closed once its last reference is
// released.
type fdCache struct {
	mu    sync.Mutex
	cap   int
	dir   string
	files map[uint32]*cachedFile
	lru   *list.List
}

func newFdCache(dir string, capacity int) *fdCache {
	if capacity <= 0 {
		capacity = DefaultFdCacheSize
	}
	return &fdCache{
		cap:   capacity,
		dir:   dir,
		files: make(map[uint32]*cachedFile),
		lru:   list.New(),
	}
}

func (c *fdCache) acquire(id uint32) (*os.File, func(), error) {
	c.mu.Lock()
	if cf, ok := c.files[id]; ok {
		cf.refs++
		c.lru.MoveToFront(cf.elem)
		c.mu.Unlock()
		return cf.file, func() { c.release(id) }, nil
	}

	f, err := os.Open(dataFilePath(c.dir, id))
	if err != nil {
		c.mu.Unlock()
		return nil, nil, err
	}
	cf := &cachedFile{id: id, file: f, refs: 1}
	cf.elem = c.lru.PushFront(cf)
	c.files[id] = cf
	c.evictLocked()
	c.mu.Unlock()

	return f, func() { c.release(id) }, nil
}

func (c *fdCache) release(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cf, ok := c.files[id]
	if !ok {
		return
	}
	cf.refs--
	if cf.refs == 0 && cf.discarded {
		c.removeLocked(cf)
	}
}

// discard invalidates the cached handle for id. Install-phase callers hold the
// database write lock, so references are normally already gone.
func (c *fdCache) discard(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cf, ok := c.files[id]
	if !ok {
		return
	}
	cf.discarded = true
	if cf.refs == 0 {
		c.removeLocked(cf)
	}
}

func (c *fdCache) closeAll() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var firstErr error
	for _, cf := range c.files {
		if err := cf.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	c.files = make(map[uint32]*cachedFile)
	c.lru.Init()
	return firstErr
}

func (c *fdCache) evictLocked() {
	for len(c.files) > c.cap {
		var victim *cachedFile
		for e := c.lru.Back(); e != nil; e = e.Prev() {
			if cf := e.Value.(*cachedFile); cf.refs == 0 {
				victim = cf
				break
			}
		}
		if victim == nil {
			return
		}
		c.removeLocked(victim)
	}
}

func (c *fdCache) removeLocked(cf *cachedFile) {
	delete(c.files, cf.id)
	c.lru.Remove(cf.elem)
	_ = cf.file.Close()
}
