package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// Schema quarantine state is one resources.Store record per tool connection,
// under kind toolSchemaQuarantineKind with the connection id as record id.
const (
	toolSchemaQuarantineKind = "tool-schema-quarantine"
	maxQuarantinedTools      = 256
	// maxQuarantineRetries bounds compare-and-swap retries after a conflict.
	maxQuarantineRetries = 5
	// maxAcceptBodyBytes bounds the body of an accept request.
	maxAcceptBodyBytes = 4 << 10
	// quarantineWriteTimeout bounds a write made after a drifted listing.
	quarantineWriteTimeout = 5 * time.Second
)

// schemaQuarantinePending holds, for this replica only, the drifts that could
// not be written. Calls of such a connection are refused until a write works.
// Keys are schemaPendingKey; values are *[]toolexec.SchemaDrift, never mutated.
var schemaQuarantinePending sync.Map

type schemaPendingKey struct {
	h          *ConnectedHandler
	tenant, id string
}

// schemaQuarantine lists the drifted tools of one connection. All is set when
// more tools drifted than the record holds, and blocks the whole connection.
type schemaQuarantine struct {
	Tools map[string]schemaQuarantineEntry `json:"tools"`
	All   bool                             `json:"all,omitempty"`
}

type schemaQuarantineEntry struct {
	Kind           string    `json:"kind"`
	ExpectedDigest string    `json:"expected_digest"`
	ActualDigest   string    `json:"actual_digest"`
	ObservedAt     time.Time `json:"observed_at"`
}

// blocks reports whether a call of tool must be refused. Pins play no part.
func (q schemaQuarantine) blocks(tool string) bool {
	_, found := q.Tools[tool]
	return q.All || found
}

// loadSchemaQuarantine returns the quarantine of a connection and the revision
// to write it back with; no record is an empty quarantine at revision 0. A
// record that cannot be read is an error, never an empty quarantine. tenant is
// the verified tenant of the caller.
func (h *ConnectedHandler) loadSchemaQuarantine(ctx context.Context, tenant, connID string) (schemaQuarantine, uint64, error) {
	record, err := h.Store.Get(ctx, tenant, toolSchemaQuarantineKind, connID)
	if errors.Is(err, resources.ErrNotFound) {
		return schemaQuarantine{}, 0, nil
	}
	if err != nil {
		return schemaQuarantine{}, 0, fmt.Errorf("read tool schema quarantine: %w", err)
	}
	var q schemaQuarantine
	if err := json.Unmarshal(record.Spec, &q); err != nil {
		return schemaQuarantine{}, 0, fmt.Errorf("decode tool schema quarantine: %w", err)
	}
	// Every write holds a tools object, so null or {} is not a stored state.
	if q.Tools == nil {
		return schemaQuarantine{}, 0, errors.New("decode tool schema quarantine: tools is missing")
	}
	return q, record.Revision, nil
}

// recordSchemaDrift merges drifts into the quarantine of a connection. An error
// means the drifts are not stored. tenant is the verified tenant of the caller.
func (h *ConnectedHandler) recordSchemaDrift(ctx context.Context, tenant, connID string, drifts []toolexec.SchemaDrift) error {
	if len(drifts) == 0 {
		return nil
	}
	var err error
	for attempt := 0; attempt <= maxQuarantineRetries; attempt++ {
		if err = h.mergeSchemaDrift(ctx, tenant, connID, drifts); !errors.Is(err, resources.ErrConflict) {
			return err
		}
	}
	return err
}

// mergeSchemaDrift is one read-merge-write attempt of recordSchemaDrift.
func (h *ConnectedHandler) mergeSchemaDrift(ctx context.Context, tenant, connID string, drifts []toolexec.SchemaDrift) error {
	q, revision, err := h.loadSchemaQuarantine(ctx, tenant, connID)
	if err != nil {
		return err
	}
	merged := make(map[string]schemaQuarantineEntry, len(q.Tools)+len(drifts))
	maps.Copy(merged, q.Tools)
	observed := h.now()
	for _, drift := range drifts {
		if _, found := merged[drift.ToolName]; !found && len(merged) >= maxQuarantinedTools {
			q.All = true
			continue
		}
		merged[drift.ToolName] = schemaQuarantineEntry{
			Kind:           drift.Kind,
			ExpectedDigest: drift.ExpectedDigest,
			ActualDigest:   drift.ActualDigest,
			ObservedAt:     observed,
		}
	}
	q.Tools = merged
	spec, err := json.Marshal(q)
	if err != nil {
		return fmt.Errorf("encode tool schema quarantine: %w", err)
	}
	record := resources.Record{TenantID: tenant, Kind: toolSchemaQuarantineKind, ID: connID, Spec: spec}
	if _, err := h.Store.Put(ctx, record, revision); err != nil {
		return fmt.Errorf("write tool schema quarantine: %w", err)
	}
	return nil
}

// installSchemaPin hands the connection's schema pins to the gateway and alerts
// on drift. In enforce mode it also quarantines drifted tools and refuses their
// calls. It wraps opts.Authorize, so call it after the authorizer is set.
// tenant is the verified tenant of the caller.
func (h *ConnectedHandler) installSchemaPin(tenant string, connection ToolConnection, opts *toolexec.Options) {
	if connection.SchemaPin == nil {
		return
	}
	id := connection.ID
	enforce := connection.SchemaPin.Mode == toolexec.SchemaPinModeEnforce
	opts.SchemaPin = connection.SchemaPin.Clone()
	opts.OnSchemaDrift = func(ctx context.Context, _ toolexec.Connection, drifts []toolexec.SchemaDrift) {
		sink := h.alertSink()
		for _, d := range drifts {
			emitToolSchemaDriftAlert(sink, tenant, id, d.ToolName, d.Kind)
		}
		if enforce {
			h.quarantineSchemaDrift(ctx, tenant, id, drifts)
		}
	}
	if !enforce {
		return
	}
	authorize := opts.Authorize
	opts.Authorize = func(ctx context.Context, trusted contracts.RequestContext, conn toolexec.Connection, request toolexec.Request) error {
		if err := authorize(ctx, trusted, conn, request); err != nil {
			return err
		}
		return h.checkSchemaQuarantine(ctx, tenant, id, request.Name)
	}
}

// quarantineSchemaDrift stores drifts seen by a listing, even when the caller
// has gone. If they cannot be written the connection is remembered as pending.
func (h *ConnectedHandler) quarantineSchemaDrift(ctx context.Context, tenant, connID string, drifts []toolexec.SchemaDrift) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quarantineWriteTimeout)
	defer cancel()
	key := schemaPendingKey{h, tenant, connID}
	// Write drifts still pending with these, so that a later retry cannot
	// quarantine a tool again from an observation older than this one.
	pending, found := schemaQuarantinePending.Load(key)
	batch := drifts
	if found {
		batch = appendNewerDrifts(*pending.(*[]toolexec.SchemaDrift), drifts)
	}
	if h.recordSchemaDrift(ctx, tenant, connID, batch) == nil {
		if found {
			// A failed delete means newer drifts arrived; they stay pending.
			schemaQuarantinePending.CompareAndDelete(key, pending)
		}
		return
	}
	tools := make([]string, 0, len(drifts))
	for _, d := range drifts {
		tools = append(tools, d.ToolName)
	}
	slog.Error("tool schema quarantine could not be written; refusing the connection's calls", "connection", connID, "tools", tools)
	added := slices.Clone(drifts)
	for {
		old, loaded := schemaQuarantinePending.LoadOrStore(key, &added)
		if !loaded {
			return
		}
		// Keep the drifts of earlier failed writes.
		merged := appendNewerDrifts(*old.(*[]toolexec.SchemaDrift), drifts)
		if schemaQuarantinePending.CompareAndSwap(key, old, &merged) {
			return
		}
	}
}

// appendNewerDrifts returns a new slice holding the drifts of older for tools
// that newer does not name, followed by newer.
func appendNewerDrifts(older, newer []toolexec.SchemaDrift) []toolexec.SchemaDrift {
	merged := slices.DeleteFunc(slices.Clone(older), func(d toolexec.SchemaDrift) bool {
		return slices.ContainsFunc(newer, func(n toolexec.SchemaDrift) bool { return n.ToolName == d.ToolName })
	})
	return append(merged, newer...)
}

// checkSchemaQuarantine refuses a call of a quarantined tool. It also refuses
// when the quarantine cannot be read, or has drifts still to be written.
func (h *ConnectedHandler) checkSchemaQuarantine(ctx context.Context, tenant, connID, tool string) error {
	unavailable := func(message string) error {
		return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: "TOOL_SCHEMA_QUARANTINE_UNAVAILABLE", Message: message}
	}
	key := schemaPendingKey{h, tenant, connID}
	for {
		pending, found := schemaQuarantinePending.Load(key)
		if !found {
			break
		}
		if err := h.recordSchemaDrift(ctx, tenant, connID, *pending.(*[]toolexec.SchemaDrift)); err != nil {
			return unavailable("tool schema quarantine could not be written")
		}
		// A failed delete means newer drifts arrived; write those too.
		schemaQuarantinePending.CompareAndDelete(key, pending)
	}
	q, _, err := h.loadSchemaQuarantine(ctx, tenant, connID)
	if err != nil {
		return unavailable("tool schema quarantine could not be read")
	}
	if q.blocks(tool) {
		return denial("tool_schema_quarantined", "tool schema changed; an admin must accept the new digest")
	}
	return nil
}

// acceptSchemaRequest names either one tool and the digest to pin, or All.
type acceptSchemaRequest struct {
	Tool   string `json:"tool"`
	Digest string `json:"digest"`
	All    bool   `json:"all"`
}

var errSchemaDigestChanged = errors.New("tool schema digest changed")

// GetSchemaQuarantine returns the stored quarantine of one tool connection.
func (h *ConnectedHandler) GetSchemaQuarantine(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	h.writeSchemaQuarantine(w, r, tenant, idParam(r))
}

func (h *ConnectedHandler) writeSchemaQuarantine(w http.ResponseWriter, r *http.Request, tenant, connID string) {
	q, _, err := h.loadSchemaQuarantine(r.Context(), tenant, connID)
	if err != nil {
		schemaQuarantineUnavailable(w, r, "tool schema quarantine could not be read")
		return
	}
	if q.Tools == nil {
		q.Tools = map[string]schemaQuarantineEntry{}
	}
	JSON(w, http.StatusOK, struct {
		Tools map[string]schemaQuarantineEntry `json:"tools"`
		All   bool                             `json:"all"`
	}{q.Tools, q.All})
}

func schemaQuarantineUnavailable(w http.ResponseWriter, r *http.Request, message string) {
	Error(w, r, http.StatusServiceUnavailable, "TOOL_SCHEMA_QUARANTINE_UNAVAILABLE", message)
}

// AcceptSchemaDigest lets an administrator lift the quarantine of one tool by
// naming the digest to pin, or clear the connection-wide flag. It is the only
// path that removes quarantine state.
func (h *ConnectedHandler) AcceptSchemaDigest(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req acceptSchemaRequest
	err := decodeStrictControlJSON(r, maxAcceptBodyBytes, &req)
	one := !req.All && req.Tool != "" && req.Digest != ""
	all := req.All && req.Tool == "" && req.Digest == ""
	if err != nil || (!one && !all) {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", `body must be {"tool","digest"} or {"all":true}`)
		return
	}
	connID := idParam(r)
	q, _, err := h.loadSchemaQuarantine(r.Context(), tenant, connID)
	if err != nil {
		schemaQuarantineUnavailable(w, r, "tool schema quarantine could not be read")
		return
	}
	if all {
		h.acceptAllSchemas(w, r, tenant, connID)
		return
	}
	entry, found := q.Tools[req.Tool]
	if !found {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "tool is not quarantined")
		return
	}
	if !h.pinAcceptedDigest(w, r, tenant, connID, entry, req) {
		return
	}
	err = h.updateSchemaQuarantine(r.Context(), tenant, connID, func(current *schemaQuarantine) error {
		// A newer observation than the one the admin accepted must stay.
		if newer, ok := current.Tools[req.Tool]; ok && newer.ActualDigest != entry.ActualDigest {
			return errSchemaDigestChanged
		}
		delete(current.Tools, req.Tool)
		return nil
	})
	switch {
	case errors.Is(err, errSchemaDigestChanged):
		Error(w, r, http.StatusConflict, "SCHEMA_DIGEST_CHANGED", "the tool drifted again; the pin may have been updated to the digest you accepted; read the quarantine and accept the new digest")
	case err != nil:
		schemaQuarantineUnavailable(w, r, "tool schema quarantine could not be updated; the tool stays quarantined")
	default:
		slog.Info("tool schema accepted", "connection", connID, "tool", req.Tool, "digest", req.Digest)
		h.writeSchemaQuarantine(w, r, tenant, connID)
	}
}

// acceptAllSchemas clears the connection-wide flag; tool entries stay.
func (h *ConnectedHandler) acceptAllSchemas(w http.ResponseWriter, r *http.Request, tenant, connID string) {
	err := h.updateSchemaQuarantine(r.Context(), tenant, connID, func(current *schemaQuarantine) error {
		current.All = false
		return nil
	})
	if err != nil {
		schemaQuarantineUnavailable(w, r, "tool schema quarantine could not be updated")
		return
	}
	slog.Info("tool schema quarantine flag cleared", "connection", connID)
	h.writeSchemaQuarantine(w, r, tenant, connID)
}

// updateSchemaQuarantine applies change to the stored record with
// compare-and-swap, and deletes a record that no longer blocks anything.
func (h *ConnectedHandler) updateSchemaQuarantine(ctx context.Context, tenant, connID string, change func(*schemaQuarantine) error) error {
	var err error
	for attempt := 0; attempt <= maxQuarantineRetries; attempt++ {
		var q schemaQuarantine
		var revision uint64
		if q, revision, err = h.loadSchemaQuarantine(ctx, tenant, connID); err != nil || revision == 0 {
			return err
		}
		if err = change(&q); err != nil {
			return err
		}
		if len(q.Tools) == 0 && !q.All {
			err = h.Store.Delete(ctx, tenant, toolSchemaQuarantineKind, connID, revision)
		} else {
			var spec []byte
			if spec, err = json.Marshal(q); err == nil {
				record := resources.Record{TenantID: tenant, Kind: toolSchemaQuarantineKind, ID: connID, Spec: spec}
				_, err = h.Store.Put(ctx, record, revision)
			}
		}
		if !errors.Is(err, resources.ErrConflict) {
			return err
		}
	}
	return err
}

// pinAcceptedDigest makes req.Digest the pin of req.Tool. The digest must be
// the observed one or the current pin. It reports false after writing a refusal.
func (h *ConnectedHandler) pinAcceptedDigest(w http.ResponseWriter, r *http.Request, tenant, connID string, entry schemaQuarantineEntry, req acceptSchemaRequest) bool {
	record, err := h.Store.Get(r.Context(), tenant, "tool-connection", connID)
	if err != nil {
		resourceError(w, r, err)
		return false
	}
	var connection ToolConnection
	if json.Unmarshal(record.Spec, &connection) != nil || connection.ID != connID {
		Error(w, r, http.StatusServiceUnavailable, "TOOL_CONFIGURATION_UNAVAILABLE", "saved tool connection is invalid")
		return false
	}
	policy := connection.SchemaPin.Clone()
	if policy == nil {
		Error(w, r, http.StatusConflict, "SCHEMA_PIN_REQUIRED", "the tool connection has no schema_pin")
		return false
	}
	if req.Digest == policy.Pins[req.Tool] {
		return true
	}
	if req.Digest != entry.ActualDigest {
		Error(w, r, http.StatusConflict, "SCHEMA_DIGEST_CHANGED", "digest is neither the observed one nor the current pin")
		return false
	}
	if policy.Pins == nil {
		policy.Pins = map[string]string{}
	}
	policy.Pins[req.Tool] = req.Digest
	raw, err := replaceSchemaPin(record.Spec, policy)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "TOOL_CONFIGURATION_UNAVAILABLE", "saved tool connection is invalid")
		return false
	}
	if err := h.validate(r.Context(), tenant, "tool-connection", connID, raw); err != nil {
		writeResourceValidationError(w, r, err)
		return false
	}
	record.Spec = raw
	if _, err := h.Store.Put(r.Context(), record, record.Revision); err != nil {
		resourceError(w, r, err)
		return false
	}
	return true
}

// replaceSchemaPin rewrites only schema_pin, keeping the values of all other
// fields as they were saved.
func replaceSchemaPin(spec []byte, policy *toolexec.SchemaPinPolicy) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(spec, &fields); err != nil {
		return nil, err
	}
	pin, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	// Field names decode case-insensitively, so drop every spelling.
	maps.DeleteFunc(fields, func(name string, _ json.RawMessage) bool { return strings.EqualFold(name, "schema_pin") })
	fields["schema_pin"] = pin
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
