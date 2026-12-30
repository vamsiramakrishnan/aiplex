package api

import (
	"context"
	"sync/atomic"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// surfaceRead is one read of a saved model surface by an access-point model
// call, handed down to the later steps of the same attempt so that they do not
// read the record again: the size limit, the backend request, ClientGateway and
// NativeModel. Between the read and NativeModel the call also does the
// shared-breaker lookup (bounded by sharedCountTimeout) and the
// execution-admission rechecks of ClientGateway and NativeModel (tenant gate
// and access-point store reads). None of these waits for quota, a queue, hooks
// or a provider. An edit of the surface made during those reads is treated like
// one made just after NativeModel's own read on the base: it is caught only by
// recheckModelSurface, which runs when quota enforcement is configured. Every
// check made after a wait for quota, a queue, hooks or a provider reads the
// store itself (recheckModelSurface) and never uses this.
//
// It is good for one NativeModel: once taken, any later step reads the store,
// so a context that outlives the attempt cannot bring an old record with it.
type surfaceRead struct {
	tenant, id string
	record     resources.Record // read only; its Spec is not to be changed
	taken      atomic.Bool
}

type surfaceReadKey struct{}

func (s *surfaceRead) holds(tenant, id string) bool {
	return s != nil && s.tenant == tenant && s.id == id && !s.taken.Load()
}

func withSurfaceRead(ctx context.Context, read *surfaceRead) context.Context {
	return context.WithValue(ctx, surfaceReadKey{}, read)
}

// backendSurface is the connection of a backend's surface: from the read the
// call has just made, or from the store.
func (h *ConnectedHandler) backendSurface(ctx context.Context, tenant, ref string, read *surfaceRead) (ModelConnection, *surfaceRead, error) {
	if read.holds(tenant, ref) {
		if connection, ok := h.validSurface(tenant, read.record); ok && connection.Surface.ID == ref {
			return connection, read, nil
		}
	}
	connection, record, err := h.readAccessPointSurface(ctx, tenant, ref)
	if err != nil {
		return connection, nil, err
	}
	return connection, &surfaceRead{tenant: tenant, id: ref, record: record}, nil
}

// handedModelSurface is the saved model surface record: the one this call has
// already read, or the store's.
func (h *ConnectedHandler) handedModelSurface(ctx context.Context, tenant, id string) (resources.Record, error) {
	if read, _ := ctx.Value(surfaceReadKey{}).(*surfaceRead); read.holds(tenant, id) {
		return read.record, nil
	}
	return h.Store.Get(ctx, tenant, "model-surface", id)
}

// takeModelSurface is handedModelSurface for the last step that wants the
// record: nothing gets it from the context after this.
func (h *ConnectedHandler) takeModelSurface(ctx context.Context, tenant, id string) (resources.Record, error) {
	if read, _ := ctx.Value(surfaceReadKey{}).(*surfaceRead); read.holds(tenant, id) && !read.taken.Swap(true) {
		return read.record, nil
	}
	return h.Store.Get(ctx, tenant, "model-surface", id)
}
