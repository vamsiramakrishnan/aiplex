package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// The embedded denial remains the fail-closed response if renewal fails.
type expiredReadOnlyHint struct{ error }

func (e expiredReadOnlyHint) Unwrap() error { return e.error }

func needsToolDiscovery(c toolexec.Connection, err error) bool {
	_, ok := err.(expiredReadOnlyHint)
	return c.Mode == toolexec.IsolatedSession && ok
}

type toolDiscoveryKey struct {
	owner       toolexec.SessionOwner
	revision    uint64
	name, grant string
}

type toolDiscovery struct {
	done chan struct{}
	ok   bool
}

// renewToolHint coalesces only concurrent discovery, never invocations. The
// leader owns its request and credentials. Followers can cancel independently
// and must each pass authorization again against the persisted hint.
func (h *ConnectedHandler) renewToolHint(ctx context.Context, trusted contracts.RequestContext, record resources.Record, connection toolexec.Connection, grant, name string, opts toolexec.Options) bool {
	if trusted.TenantID != record.TenantID || trusted.ResourceID != record.ID || opts.List == nil || opts.BeforeDispatch == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	owner := toolexec.SessionOwner{TenantID: trusted.TenantID, ConnectionID: record.ID, PrincipalID: trusted.PrincipalID, ActorID: trusted.ActorID}
	if ap := accessPointCallFrom(ctx); ap != nil {
		owner.AccessPointID = ap.ID
	}
	key := toolDiscoveryKey{owner: owner, revision: record.Revision, name: name, grant: grant}
	flight := &toolDiscovery{done: make(chan struct{})}
	current := func(ctx context.Context) bool {
		c, err := h.Store.Get(ctx, record.TenantID, record.Kind, record.ID)
		return err == nil && c.TenantID == record.TenantID && c.Kind == record.Kind && c.ID == record.ID && c.Revision == record.Revision
	}
	if existing, loaded := h.toolDiscoveries.LoadOrStore(key, flight); loaded {
		flight = existing.(*toolDiscovery)
		select {
		case <-ctx.Done():
			return false
		case <-flight.done:
			return flight.ok && ctx.Err() == nil && current(ctx)
		}
	}
	defer h.toolDiscoveries.Delete(key)
	defer close(flight.done)
	if _, known, expired := h.readOnlyHintState(ctx, record.TenantID, record, name); !expired {
		flight.ok = known && current(ctx)
		return flight.ok
	}

	tool, listed := discoverToolHint(ctx, trusted, connection, name, opts, current)
	if !listed {
		return false
	}
	saved := h.mergeAnnotations(ctx, record.TenantID, record, map[string]bool{name: true}, []toolexec.ListedTool{tool}, true, name)
	flight.ok = saved && tool.ReadOnlyHint != nil && ctx.Err() == nil && current(ctx)
	return flight.ok
}

// discoverToolHint distinguishes an unavailable list from a successful
// response that no longer advertises the tool. Only the latter clears a hint.
func discoverToolHint(ctx context.Context, trusted contracts.RequestContext, connection toolexec.Connection, name string, opts toolexec.Options, current func(context.Context) bool) (toolexec.ListedTool, bool) {
	// One bounded page in a separate isolated session. Use the normal list
	// parser, schema pins, endpoint and credential fences. The synthetic RPC
	// carries no caller-controlled headers, arguments, cursor or session.
	before := opts.BeforeDispatch
	opts.BeforeDispatch = func(ctx context.Context) error {
		if err := before(ctx); err != nil {
			return err
		}
		if !current(ctx) {
			return &execution.StatusError{Status: 409, Code: "TOOL_AUTHORIZATION_CHANGED", Message: "tool connection changed"}
		}
		return nil
	}
	opts.Context = func(*http.Request) (contracts.RequestContext, error) { return trusted, nil }
	var found []toolexec.ListedTool
	listed := false
	list := *opts.List
	list.Observe = func(_ context.Context, _ contracts.RequestContext, tools []toolexec.ListedTool) {
		listed = true
		for _, tool := range tools {
			if tool.Name == name {
				found = append(found, tool)
			}
		}
	}
	opts.List = &list
	gateway, err := toolexec.NewGateway(connection, opts)
	if err != nil {
		return toolexec.ListedTool{}, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		return toolexec.ListedTool{}, false
	}
	out := &bufferedResponse{header: http.Header{}}
	req.Header.Set("Content-Type", "application/json")
	gateway.ServeHTTP(out, req)
	if out.status != http.StatusOK || !listed || ctx.Err() != nil || !current(ctx) {
		return toolexec.ListedTool{}, false
	}
	if len(found) != 1 {
		return toolexec.ListedTool{Name: name}, true
	}
	return found[0], true
}
