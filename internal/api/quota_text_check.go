package api

import (
	"crypto/sha256"
	"encoding/json"
	"sync"
)

// quotaTextCheck remembers the result of a text profile check for one call. The
// check reads the whole request, and it runs twice: when the call is admitted and
// again just before it is sent. For a long prompt the second reading costs as
// much memory as the first and finds the same thing, because the result depends
// only on the binding and the bytes of the request. The second check therefore
// reuses the first result when both are the same, and checks again otherwise:
// a request that changed in between is read anew.
type quotaTextCheck struct {
	mu      sync.Mutex
	done    bool
	key     [sha256.Size]byte
	output  int64
	refusal error
}

// run returns what check finds, or the result of an earlier run for the same
// binding and the same bytes. A nil quotaTextCheck always runs check.
func (c *quotaTextCheck) run(binding QuotaBinding, body []byte, check func() (int64, error)) (int64, error) {
	if c == nil {
		return check()
	}
	key, ok := quotaTextCheckKey(binding, body)
	if !ok {
		return check()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done && c.key == key {
		return c.output, c.refusal
	}
	output, refusal := check()
	c.done, c.key, c.output, c.refusal = true, key, output, refusal
	return output, refusal
}

// quotaTextCheckKey covers the whole binding, not only the fields the checks read
// today, and every byte of the request.
func quotaTextCheckKey(binding QuotaBinding, body []byte) ([sha256.Size]byte, bool) {
	described, err := json.Marshal(binding)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	h := sha256.New()
	var n [8]byte
	for i, size := 0, len(described); i < 8; i++ {
		n[i] = byte(size >> (8 * i))
	}
	h.Write(n[:])
	h.Write(described)
	h.Write(body)
	var key [sha256.Size]byte
	h.Sum(key[:0])
	return key, true
}
