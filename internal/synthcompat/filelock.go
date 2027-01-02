package synthcompat

import (
	"path/filepath"
	"sync"
)

type fileLockEntry struct {
	mu       *sync.Mutex
	refCount int
}

// FileLockManager serializes concurrent operations targeting the same
// canonical file path using reference-counted per-path mutexes.
type FileLockManager struct {
	mu    sync.Mutex
	locks map[string]*fileLockEntry
}

// NewFileLockManager creates an empty FileLockManager.
func NewFileLockManager() *FileLockManager {
	return &FileLockManager{
		locks: make(map[string]*fileLockEntry),
	}
}

func canonicalLockPath(path string) string {
	cleaned := filepath.Clean(path)
	if abs, err := filepath.Abs(cleaned); err == nil {
		return abs
	}
	return cleaned
}

// Acquire blocks until the lock for path is acquired.
func (m *FileLockManager) Acquire(path string) {
	key := canonicalLockPath(path)
	m.mu.Lock()
	entry, exists := m.locks[key]
	if !exists {
		entry = &fileLockEntry{mu: &sync.Mutex{}}
		m.locks[key] = entry
	}
	entry.refCount++
	m.mu.Unlock()
	entry.mu.Lock()
}

// Release unlocks path and removes the entry when no callers remain.
func (m *FileLockManager) Release(path string) {
	key := canonicalLockPath(path)
	m.mu.Lock()
	entry, exists := m.locks[key]
	if !exists {
		m.mu.Unlock()
		return
	}
	entry.refCount--
	if entry.refCount <= 0 {
		delete(m.locks, key)
	}
	m.mu.Unlock()
	entry.mu.Unlock()
}

// TryAcquire attempts to acquire the lock for path without blocking.
func (m *FileLockManager) TryAcquire(path string) bool {
	key := canonicalLockPath(path)
	m.mu.Lock()
	entry, exists := m.locks[key]
	if !exists {
		entry = &fileLockEntry{mu: &sync.Mutex{}}
		m.locks[key] = entry
	}
	entry.refCount++
	m.mu.Unlock()
	acquired := entry.mu.TryLock()
	if !acquired {
		m.mu.Lock()
		entry.refCount--
		if entry.refCount <= 0 {
			delete(m.locks, key)
		}
		m.mu.Unlock()
	}
	return acquired
}
