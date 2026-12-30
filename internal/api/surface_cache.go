package api

import (
	"bytes"
	"encoding/json"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Bounds of surfaceCache. A tenant can grow it, so both the number of entries
// and the stored specification bytes are capped; decoded values are
// proportional to those bytes. When full, arbitrary entries are evicted. A
// specification above maxCachedSurfaceSpec is decoded on every call.
const (
	maxCachedSurfaces     = 4096
	maxCachedSurfaceBytes = 16 << 20
	maxCachedSurfaceSpec  = 64 << 10
)

type surfaceKey struct{ tenant, id string }

// cachedSurface is immutable once stored.
type cachedSurface struct {
	spec  []byte
	conn  ModelConnection
	valid bool // conn.Surface.Validate passed
}

// surfaceCache keeps the decoded form of saved model surfaces. The store is
// still read on every call. An entry is used only while the stored
// specification is byte for byte the one it was decoded from, so an update, or
// a delete and recreate, is seen at once. Failures are never kept. The zero
// value is ready to use.
type surfaceCache struct {
	mu      sync.RWMutex
	entries map[surfaceKey]cachedSurface
	bytes   int
}

func (c *surfaceCache) lookup(key surfaceKey, spec []byte) (cachedSurface, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.entries[key]
	return entry, ok && bytes.Equal(entry.spec, spec)
}

func (c *surfaceCache) store(key surfaceKey, entry cachedSurface) {
	size := len(entry.spec)
	if size > maxCachedSurfaceSpec {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[key]; ok {
		c.bytes -= len(old.spec)
		delete(c.entries, key)
	}
	for k, old := range c.entries {
		if len(c.entries) < maxCachedSurfaces && c.bytes+size <= maxCachedSurfaceBytes {
			break
		}
		c.bytes -= len(old.spec)
		delete(c.entries, k)
	}
	if c.entries == nil {
		c.entries = map[surfaceKey]cachedSurface{}
	}
	c.entries[key] = entry
	c.bytes += size
}

// decodeSurface is json.Unmarshal of a model-surface record into a
// ModelConnection. The caller owns the result.
func (h *ConnectedHandler) decodeSurface(tenant string, record resources.Record) (ModelConnection, error) {
	key := surfaceKey{tenant, record.ID}
	if entry, ok := h.surfaces.lookup(key, record.Spec); ok {
		return entry.conn.Clone(), nil
	}
	var conn ModelConnection
	if err := json.Unmarshal(record.Spec, &conn); err != nil {
		return conn, err
	}
	h.surfaces.store(key, cachedSurface{spec: bytes.Clone(record.Spec), conn: conn.Clone()})
	return conn, nil
}

// validSurface is decodeSurface followed by Surface.Validate. Validation reads
// nothing but the surface, so its success is kept with the decode. ok is false
// when either fails. The caller checks the surface ID and owns the result.
func (h *ConnectedHandler) validSurface(tenant string, record resources.Record) (ModelConnection, bool) {
	key := surfaceKey{tenant, record.ID}
	if entry, ok := h.surfaces.lookup(key, record.Spec); ok && entry.valid {
		return entry.conn.Clone(), true
	}
	conn, err := h.decodeSurface(tenant, record)
	if err != nil || conn.Surface.Validate() != nil {
		return conn, false
	}
	h.surfaces.store(key, cachedSurface{spec: bytes.Clone(record.Spec), conn: conn.Clone(), valid: true})
	return conn, true
}
