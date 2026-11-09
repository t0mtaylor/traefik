package quantum

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	dictBasePath string
	dictMu       sync.RWMutex
	archetypeCache map[int][]byte
	domainCache    map[int][]byte
	cacheOnce      sync.Once
)

func initCacheMaps() {
	archetypeCache = make(map[int][]byte)
	domainCache = make(map[int][]byte)
}

// SetDictBasePath sets the base directory for dictionary files.
// This should be the project root containing the dicts/ directory.
func SetDictBasePath(path string) {
	dictMu.Lock()
	defer dictMu.Unlock()
	dictBasePath = path
	cacheOnce.Do(initCacheMaps)
	// Clear caches when path changes
	archetypeCache = make(map[int][]byte)
	domainCache = make(map[int][]byte)
}

// LoadArchetypeDict loads an archetype dictionary by index (0-7).
// Results are cached after the first load.
func LoadArchetypeDict(index int) ([]byte, error) {
	if index < 0 || index >= len(ArchetypeDicts) {
		return nil, wrapErr(ErrDictNotFound, fmt.Sprintf("archetype dict index %d out of range", index))
	}

	dictMu.RLock()
	if archetypeCache != nil {
		if data, ok := archetypeCache[index]; ok {
			dictMu.RUnlock()
			return data, nil
		}
	}
	base := dictBasePath
	dictMu.RUnlock()

	if base == "" {
		return nil, wrapErr(ErrDictNotFound, "dict base path not set - call SetDictBasePath first")
	}

	path := filepath.Join(base, ArchetypeDicts[index].Path)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, wrapErr(ErrDictNotFound, fmt.Sprintf("%s: %v", path, err))
	}

	dictMu.Lock()
	cacheOnce.Do(initCacheMaps)
	archetypeCache[index] = data
	dictMu.Unlock()

	return data, nil
}

// LoadDomainDict loads a domain dictionary by index (0-89).
// Results are cached after the first load.
func LoadDomainDict(index int) ([]byte, error) {
	if index < 0 || index >= len(DomainDicts) {
		return nil, wrapErr(ErrDictNotFound, fmt.Sprintf("domain dict index %d out of range", index))
	}

	dictMu.RLock()
	if domainCache != nil {
		if data, ok := domainCache[index]; ok {
			dictMu.RUnlock()
			return data, nil
		}
	}
	base := dictBasePath
	dictMu.RUnlock()

	if base == "" {
		return nil, wrapErr(ErrDictNotFound, "dict base path not set - call SetDictBasePath first")
	}

	path := filepath.Join(base, DomainDicts[index].Path)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, wrapErr(ErrDictNotFound, fmt.Sprintf("%s: %v", path, err))
	}

	dictMu.Lock()
	cacheOnce.Do(initCacheMaps)
	domainCache[index] = data
	dictMu.Unlock()

	return data, nil
}
