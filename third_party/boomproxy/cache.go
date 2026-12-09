package boomproxy

// EncodeCache: the web-text ENCODE-ONCE cache (one per process), the Go counterpart of nginx's
// per-worker and Apache's per-child cache.
//
// WHAT THE KEY IS, AND WHY NOTHING FROM THE REQUEST IS IN IT. A hit returns the 0x28 / 0x1B
// frame of a body the caller ALREADY HOLDS: the key's first field is the full sha256 of that
// body, compared together with its length, so a lookup can only ever return an encoding of bytes
// the response itself carries. Beyond the body, the key holds only server-side and
// response-side identity:
//   - the content type (0x28 dictionaries are per type);
//   - the operator-configured scope (e.g. one virtual server), never a request header (the nginx
//     87c36a44 design put Host in the key and 3a51bba7 removed it: an attacker-chosen Host made
//     every request a distinct entry, so 1,000 Hosts filled the cache with one body);
//   - the response's ETag / Last-Modified;
//   - the dictionary-registry sha256 and the libboom_lz ffi version, so neither a dictionary update
//     nor a library upgrade can serve a frame built against the old set.
// The FULL KEY is compared (a Go map compares the struct), never a truncated hash. Go maps are
// seeded per process, so bucket placement is not attacker-predictable.
//
// BOUNDED: the byte cap (WebTextConfig.CacheSize) counts the frame AND a fixed per-entry overhead
// plus the key's strings, so many tiny entries cannot exceed it either. LRU eviction with O(1)
// unlink (container/list). A frame larger than the whole cap is never stored.

import (
	"container/list"
	"crypto/sha256"
	"sync"
)

// cacheEntryOverhead is the bookkeeping charged per entry on top of its frame and key strings:
// the key struct, list element and map slot (an upper bound for a 64-bit build).
const cacheEntryOverhead = 256

// CacheKey identifies one cached encoding. Build it with NewCacheKey.
type CacheKey struct {
	sum         [sha256.Size]byte
	length      int64
	contentType string
	scope       string
	validator   string
	registry    string
	ffi         int
}

// NewCacheKey keys body for the cache. scope is OPERATOR configuration (never request data);
// etag / lastModified are the RESPONSE's validators ("" when absent); registrySHA and ffi identify
// the dictionaries and library that encoded it (boom.PrimedTextRegistrySHA256, boom.NativeVersion).
func NewCacheKey(body []byte, contentType, scope, etag, lastModified, registrySHA string, ffi int) CacheKey {
	return CacheKey{
		sum:         sha256.Sum256(body),
		length:      int64(len(body)),
		contentType: contentType,
		scope:       scope,
		validator:   etag + "\x00" + lastModified,
		registry:    registrySHA,
		ffi:         ffi,
	}
}

func (k CacheKey) cost(frameLen int) int64 {
	return int64(frameLen) + cacheEntryOverhead +
		int64(len(k.contentType)+len(k.scope)+len(k.validator)+len(k.registry))
}

// CachedFrame is one stored encoding.
type CachedFrame struct {
	Frame  []byte
	Engine string // e.g. "ppt28-interactive", "ppt28-batch", "ppmd-text"
}

type cacheItem struct {
	key   CacheKey
	value CachedFrame
	cost  int64
}

// EncodeCache is safe for concurrent use.
type EncodeCache struct {
	mu        sync.Mutex
	capBytes  int64
	usedBytes int64
	lru       *list.List // front = most recently used
	items     map[CacheKey]*list.Element
	stats     CacheStats
}

// CacheStats counts what the cache did (exposed for logs and the debug headers).
type CacheStats struct {
	Hits, Misses, Stores, Replaces, Evictions, TooLarge int64
}

// NewEncodeCache returns a cache capped at capBytes; capBytes <= 0 returns nil (no cache), and
// every method of a nil *EncodeCache is a no-op miss.
func NewEncodeCache(capBytes int64) *EncodeCache {
	if capBytes <= 0 {
		return nil
	}
	return &EncodeCache{capBytes: capBytes, lru: list.New(), items: map[CacheKey]*list.Element{}}
}

// Get returns the stored encoding for key, if any.
func (c *EncodeCache) Get(key CacheKey) (CachedFrame, bool) {
	if c == nil {
		return CachedFrame{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		c.stats.Misses++
		return CachedFrame{}, false
	}
	c.lru.MoveToFront(el)
	c.stats.Hits++
	return el.Value.(*cacheItem).value, true
}

// Put stores (or replaces: a background fill may store a smaller batch frame over the request
// frame) the encoding for key. It reports whether the frame was stored; one larger than the whole
// cap is not.
func (c *EncodeCache) Put(key CacheKey, v CachedFrame) bool {
	if c == nil {
		return false
	}
	cost := key.cost(len(v.Frame))
	c.mu.Lock()
	defer c.mu.Unlock()
	if cost > c.capBytes {
		c.stats.TooLarge++
		return false
	}
	frame := append([]byte(nil), v.Frame...) // the caller's buffer is not ours to keep
	if el, ok := c.items[key]; ok {
		it := el.Value.(*cacheItem)
		c.usedBytes += cost - it.cost
		it.value, it.cost = CachedFrame{Frame: frame, Engine: v.Engine}, cost
		c.lru.MoveToFront(el)
		c.stats.Replaces++
	} else {
		c.items[key] = c.lru.PushFront(&cacheItem{key: key, value: CachedFrame{Frame: frame, Engine: v.Engine}, cost: cost})
		c.usedBytes += cost
		c.stats.Stores++
	}
	for c.usedBytes > c.capBytes {
		el := c.lru.Back()
		it := el.Value.(*cacheItem)
		c.lru.Remove(el)
		delete(c.items, it.key)
		c.usedBytes -= it.cost
		c.stats.Evictions++
	}
	return true
}

// Len, Used and Stats report the cache's state.
func (c *EncodeCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

func (c *EncodeCache) Used() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usedBytes
}

func (c *EncodeCache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}
