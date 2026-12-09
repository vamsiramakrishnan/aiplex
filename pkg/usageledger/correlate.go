package usageledger

import (
	"regexp"
	"strings"
)

// A reported record (harness telemetry) and a managed record (the access
// point exchange) can describe the same model request. Summaries must not add
// both. Records are matched only on an explicit key both sides carry, always
// within one tenant and one verified principal:
//
//   - client_request_id: the harness's per-request id (Claude Code's
//     client_request_id, sent upstream as X-Client-Request-Id) on both sides;
//   - trace and span: the managed record's caller_span_id (the span id in the
//     traceparent the harness sent) equals the reported event's own span id,
//     and the trace ids are equal;
//   - request_id: both sides carry the same X-Request-Id the caller chose. The
//     server-generated form ("req-<token>-<number>") is never used as a
//     key, and the API never takes an id of that form from a caller;
//   - trace only, as a fallback: the reported event is in a trace the caller
//     propagated (the managed record continued it) but its span is not the
//     request's. Claude Code's log events are an example: they carry the
//     interaction's trace id but not the LLM request span's id. A trace can hold
//     several requests, so each managed record absorbs at most one reported
//     record this way.
//
// With no shared key the records are kept apart and are not guessed together
// by model, time or token counts.

// serverRequestID matches request ids the API generates itself: req-<token>-<n>
// with a random 16-hex token per process, and the older req-<n>, which records
// written before the token was added still carry.
var serverRequestID = regexp.MustCompile(`^req-(?:[0-9a-f]{16}-)?[0-9]+$`)

// IsServerRequestID reports whether id has the form the API generates. Such an
// id is never a correlation key, and the API never accepts one from a caller.
func IsServerRequestID(id string) bool { return serverRequestID.MatchString(id) }

func correlationKey(kind, principal string, parts ...string) string {
	for _, p := range parts {
		if p == "" {
			return ""
		}
	}
	return kind + "\x00" + principal + "\x00" + strings.Join(parts, "\x00")
}

func correlationPlane(plane string) string {
	if plane == "" {
		return PlaneLLM
	}
	return plane
}

// exactKeys are keys that identify one request within its plane.
func exactKeys(r Record) []string {
	if r.PrincipalID == "" {
		return nil
	}
	plane := correlationPlane(r.Plane)
	var keys []string
	add := func(k string) {
		if k != "" {
			keys = append(keys, k)
		}
	}
	add(correlationKey("client", r.PrincipalID, plane, r.ClientRequestID))
	switch r.Source {
	case SourceManaged, SourceEgressCallout:
		add(correlationKey("trace", r.PrincipalID, plane, r.TraceID, r.CallerSpanID))
	case SourceReported:
		add(correlationKey("trace", r.PrincipalID, plane, r.TraceID, r.SpanID))
	}
	if r.RequestID != "" && !serverRequestID.MatchString(r.RequestID) {
		add(correlationKey("request", r.PrincipalID, plane, r.RequestID))
	}
	return keys
}

// traceKey is the weaker key shared by every request of one plane in one propagated trace.
func traceKey(r Record) string {
	if r.PrincipalID == "" {
		return ""
	}
	plane := correlationPlane(r.Plane)
	switch r.Source {
	case SourceManaged, SourceEgressCallout:
		// Only a trace the caller propagated says anything about the caller.
		if r.CallerSpanID == "" {
			return ""
		}
		return correlationKey("tracelevel", r.PrincipalID, plane, r.TraceID)
	case SourceReported:
		return correlationKey("tracelevel", r.PrincipalID, plane, r.TraceID)
	}
	return ""
}

// CorrelationKeys returns every key under which a record can be matched.
func CorrelationKeys(r Record) []string {
	keys := exactKeys(r)
	if k := traceKey(r); k != "" {
		keys = append(keys, k)
	}
	return keys
}

type managedEntry struct{ used bool }

// ManagedKeys indexes managed records by correlation key. The nil value
// correlates nothing.
type ManagedKeys struct {
	exact map[string][]*managedEntry
	trace map[string][]*managedEntry
}

// NewManagedKeys returns an empty index.
func NewManagedKeys() *ManagedKeys {
	return &ManagedKeys{exact: map[string][]*managedEntry{}, trace: map[string][]*managedEntry{}}
}

// AddManaged records a managed record's keys.
func (m *ManagedKeys) AddManaged(r Record) {
	if m == nil || !IsAuthoritativeManagedSource(r.Source) {
		return
	}
	entry := &managedEntry{}
	for _, k := range exactKeys(r) {
		m.exact[k] = append(m.exact[k], entry)
	}
	if k := traceKey(r); k != "" {
		m.trace[k] = append(m.trace[k], entry)
	}
}

// CorrelatesExact matches r against an unused managed record sharing one of r's
// exact correlation keys and consumes that managed record on a hit.
func (m *ManagedKeys) CorrelatesExact(r Record) bool {
	if m == nil || r.Source != SourceReported {
		return false
	}
	for _, k := range exactKeys(r) {
		entries := m.exact[k]
		if len(entries) == 0 {
			continue
		}
		for _, entry := range entries {
			if !entry.used {
				entry.used = true
				return true
			}
		}
		return true
	}
	return false
}

// CorrelatesTrace matches r against an unused managed record sharing r's trace
// key and consumes that managed record on a hit.
func (m *ManagedKeys) CorrelatesTrace(r Record) bool {
	if m == nil || r.Source != SourceReported {
		return false
	}
	if k := traceKey(r); k != "" {
		for _, entry := range m.trace[k] {
			if !entry.used {
				entry.used = true
				return true
			}
		}
	}
	return false
}

// Correlates reports whether a reported record describes a request that has a
// managed record in the same plane. An exact key matches an unused record it
// names; the trace fallback uses up one not yet matched managed record of the trace.
func (m *ManagedKeys) Correlates(r Record) bool {
	return m.CorrelatesExact(r) || m.CorrelatesTrace(r)
}

// ManagedTraceEvidence indexes authoritative managed records by verified principal
// and caller-propagated W3C trace ID (or request ID) so client-reported events
// can be corroborated across planes at read time without changing stored records.
type ManagedTraceEvidence struct {
	byTrace     map[string][]Record
	byRequestID map[string][]Record
}

// NewManagedTraceEvidence constructs an empty cross-plane corroboration index.
func NewManagedTraceEvidence() *ManagedTraceEvidence {
	return &ManagedTraceEvidence{
		byTrace:     map[string][]Record{},
		byRequestID: map[string][]Record{},
	}
}

// AddManaged indexes an authoritative managed record if its trace was propagated
// by the caller (CallerSpanID != "") or it carries a server/caller RequestID.
func (e *ManagedTraceEvidence) AddManaged(r Record) {
	if e == nil || !IsAuthoritativeManagedSource(r.Source) || r.PrincipalID == "" {
		return
	}
	if r.TraceID != "" && r.CallerSpanID != "" {
		k := r.PrincipalID + "\x00" + r.TraceID
		e.byTrace[k] = append(e.byTrace[k], r)
	}
	if r.RequestID != "" {
		k := r.PrincipalID + "\x00" + r.RequestID
		e.byRequestID[k] = append(e.byRequestID[k], r)
	}
}

// Match reports whether r matches one or more authoritative managed exchanges for
// the same principal via propagated TraceID or ParentRequestID, returning deduplicated
// managed PlaneLLM records in those traces for attribution.
func (e *ManagedTraceEvidence) Match(r Record) (bool, []Record) {
	if e == nil || r.Source != SourceReported || r.PrincipalID == "" {
		return false, nil
	}
	var matched bool
	var llm []Record
	seen := map[string]struct{}{}
	collect := func(recs []Record) {
		if len(recs) == 0 {
			return
		}
		matched = true
		for _, m := range recs {
			if m.Plane != PlaneLLM {
				continue
			}
			if m.ID != "" {
				if _, dup := seen[m.ID]; dup {
					continue
				}
				seen[m.ID] = struct{}{}
			}
			llm = append(llm, m)
		}
	}
	if r.TraceID != "" {
		collect(e.byTrace[r.PrincipalID+"\x00"+r.TraceID])
	}
	if r.ParentRequestID != "" {
		collect(e.byRequestID[r.PrincipalID+"\x00"+r.ParentRequestID])
	}
	return matched, llm
}
