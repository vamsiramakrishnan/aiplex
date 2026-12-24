package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
)

// jsonMarshal kept as a tiny wrapper so the SSE helper above doesn't
// depend on json directly in its hot path (and to mirror the package's
// existing writeJSON convention).
func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// SSEHandler provides Server-Sent Events for live dashboard updates.
type SSEHandler struct {
	store registry.SSEStore
	// Drain, when set, ends the streams once the server drains. They have no
	// end of their own and would use up the whole drain budget.
	Drain *DrainGate
}

// NewSSEHandler creates an SSE handler.
func NewSSEHandler(store registry.SSEStore) *SSEHandler {
	return &SSEHandler{store: store}
}

// Stream sends periodic dashboard updates via Server-Sent Events.
// Clients connect to GET /events/stream and receive JSON payloads every
// 5 seconds. This replaces polling for the Console dashboard.
//
// when `?run_id=<id>` is supplied, the stream switches
// to per-run mode — it tails execution_events from from_seq=N and emits
// one SSE event per new row (kind="run_event") plus periodic
// "run_summary" snapshots. The Console's RunDetail panel uses this
// instead of useQuery(refetchInterval) so a busy agent's timeline
// stays current without polling.
func (h *SSEHandler) Stream(w http.ResponseWriter, r *http.Request) {
	// Identity is established by middleware from headers before this handler
	// runs; a ?token= query parameter is not accepted (it never authenticated,
	// and bearer tokens in URLs end up in proxy and browser logs).

	flusher, ok := w.(http.Flusher)
	if !ok {
		Error(w, r, http.StatusInternalServerError, "SSE_UNSUPPORTED", "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	if runID := r.URL.Query().Get("run_id"); runID != "" {
		h.streamRun(w, flusher, r, runID)
		return
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	// Send initial state immediately
	h.sendStats(w, flusher, r)

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if h.Drain.Draining() {
				return
			}
			h.sendStats(w, flusher, r)
		}
	}
}

// streamRun tails a single run's events. Polls the store every 500ms;
// emits an SSE event for each new row above the high-water seq, plus a
// summary snapshot every 5 seconds for clients that want both views.
// Server-side polling is cheap (the store has a per-run index) and
// portable across SQLite / Firestore / future Postgres backends.
func (h *SSEHandler) streamRun(w http.ResponseWriter, flusher http.Flusher, r *http.Request, runID string) {
	ctx := r.Context()
	fromSeq := int64(0)
	// initial backlog — send everything we know so the client doesn't
	// have to poll once on connect.
	if events, err := h.store.ListExecutionEvents(ctx, runID, 0, 1000); err == nil {
		for _, ev := range events {
			writeSSEJSON(w, "run_event", ev)
			if ev.Seq >= fromSeq {
				fromSeq = ev.Seq + 1
			}
		}
		if run, err := h.store.GetExecutionRun(ctx, runID); err == nil {
			writeSSEJSON(w, "run_summary", run)
		}
		flusher.Flush()
	}

	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	summaryTick := time.NewTicker(5 * time.Second)
	defer summaryTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if h.Drain.Draining() {
				return
			}
			events, err := h.store.ListExecutionEvents(ctx, runID, fromSeq, 200)
			if err != nil {
				continue
			}
			for _, ev := range events {
				writeSSEJSON(w, "run_event", ev)
				if ev.Seq >= fromSeq {
					fromSeq = ev.Seq + 1
				}
			}
			if len(events) > 0 {
				flusher.Flush()
			}
		case <-summaryTick.C:
			if run, err := h.store.GetExecutionRun(ctx, runID); err == nil {
				writeSSEJSON(w, "run_summary", run)
				flusher.Flush()
			}
		}
	}
}

// writeSSEJSON writes v as one named event. A write error is left to the
// request context: the client has gone and the next poll ends the stream.
func writeSSEJSON(w http.ResponseWriter, event string, v any) {
	_ = sse.WriteEvent(w, sse.Event{Type: event, Data: []byte(mustJSON(v))})
}

func mustJSON(v any) string {
	b, err := jsonMarshal(v)
	if err != nil {
		return `{"error":"marshal"}`
	}
	return string(b)
}

// statsPayload reads the dashboard figures. A figure whose store read failed is
// nil (JSON null): unknown is never zero, so the client keeps its last known
// value instead of showing 0.
func (h *SSEHandler) statsPayload(ctx context.Context, now time.Time) map[string]any {
	out := map[string]any{
		"total_instances": nil, "running": nil, "mcplex": nil, "a2aplex": nil, "llmplex": nil, "skillsplex": nil,
		"agents": nil, "delegations": nil, "delegations_recorded_total": nil, "denials": nil,
		"timestamp": now.Format(time.RFC3339),
	}
	if instances, err := h.store.ListInstances(ctx, ""); err == nil {
		var running, mcplex, a2aplex, llmplex, skillsplex int
		for _, inst := range instances {
			if inst.Status == "running" {
				running++
			}
			switch inst.Plane {
			case "mcplex":
				mcplex++
			case "a2aplex":
				a2aplex++
			case "llmplex":
				llmplex++
			case "skillsplex":
				skillsplex++
			}
		}
		out["total_instances"], out["running"] = len(instances), running
		out["mcplex"], out["a2aplex"], out["llmplex"], out["skillsplex"] = mcplex, a2aplex, llmplex, skillsplex
	}
	if agents, err := h.store.ListAgents(ctx); err == nil {
		out["agents"] = len(agents)
	}
	if delegations, err := h.store.CountDelegations(ctx); err == nil {
		out["delegations"] = delegations
		out["delegations_recorded_total"] = delegations
	}
	if denials, err := h.store.CountPolicyDenialsSince(ctx, now.Add(-24*time.Hour)); err == nil {
		out["denials"] = denials
	}
	return out
}

func (h *SSEHandler) sendStats(w http.ResponseWriter, flusher http.Flusher, r *http.Request) {
	writeSSEJSON(w, "stats", h.statsPayload(r.Context(), time.Now()))
	flusher.Flush()
}
