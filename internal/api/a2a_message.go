package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/sse"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// a2aVersionAccepted reports whether the A2A version a message/* request names,
// in the A2A-Version header or else the query parameter, is one the gateway
// speaks. A request that names none is taken as 0.3.
func a2aVersionAccepted(r *http.Request) bool {
	version := r.Header.Get("A2A-Version")
	if version == "" {
		version = r.URL.Query().Get("A2A-Version")
	}
	if version == "" || version == "0.3" {
		return true
	}
	patch, found := strings.CutPrefix(version, "0.3.")
	return found && patch != "" && strings.Trim(patch, "0123456789") == ""
}

// bindA2AAnswer makes the caller the owner of every task and context that the
// unary answer to a message/send names. An answer that cannot be read is an
// error. A JSON-RPC error from the agent names none and is passed on.
func (h *A2AGatewayHandler) bindA2AAnswer(ctx context.Context, trusted contracts.RequestContext, connID, endpoint, op string, requestID json.RawMessage, body []byte) error {
	refs, rpcError, err := a2aprotocol.MessageResponseRefs(body, requestID)
	if err != nil || rpcError {
		return err
	}
	return h.bindA2ARefs(ctx, trusted, connID, endpoint, op, refs)
}

// collectA2ARefs returns a stream's OnResult: it adds the IDs each result names
// to refs, each once. A result that cannot be read ends the stream with an error
// that repeats nothing the agent sent.
func collectA2ARefs(refs *a2aprotocol.Refs) func(json.RawMessage) error {
	add := func(ids []string, more []string) []string {
		for _, id := range more {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		return ids
	}
	return func(result json.RawMessage) error {
		got, err := a2aprotocol.ResultRefs(result)
		if err != nil {
			return fmt.Errorf("%w: a stream result cannot be read", a2aprotocol.ErrInvalidResponse)
		}
		refs.TaskIDs = add(refs.TaskIDs, got.TaskIDs)
		refs.ContextIDs = add(refs.ContextIDs, got.ContextIDs)
		return nil
	}
}

// bindA2ARefs binds the IDs an agent answered with to the caller, or fails for
// the first one that another caller owns or that cannot be stored. The answer
// must not be written when it fails.
func (h *A2AGatewayHandler) bindA2ARefs(ctx context.Context, trusted contracts.RequestContext, connID, endpoint, op string, refs a2aprotocol.Refs) error {
	action := cloudagents.Action{Context: trusted, ConnectionID: connID, Operation: op, Dispatch: true}
	for _, id := range refs.TaskIDs {
		action.TaskID = id
		if err := h.deps.CheckTask(ctx, action, endpoint); err != nil {
			return withheldA2AAnswer(err)
		}
	}
	action.TaskID = ""
	for _, id := range refs.ContextIDs {
		if err := h.deps.CheckContext(ctx, action, id, endpoint); err != nil {
			return withheldA2AAnswer(err)
		}
	}
	return nil
}

// withheldA2AAnswer keeps the status and code of a refused ID and drops the
// message, which names an ID the agent chose and the caller may not own.
func withheldA2AAnswer(err error) error {
	var failure *execution.StatusError
	if !errors.As(err, &failure) {
		return err
	}
	return &execution.StatusError{Status: failure.Status, Code: failure.Code,
		Message: "upstream A2A answer was withheld: a task or context it names could not be made yours"}
}

// sharedAgentMessage answers message/send and message/stream for a shared agent
// the caller can see. The agent keeps no task and no conversation: each message
// is one fresh run, answered with one Message. A context ID the caller sends is
// echoed, and belongs to its first caller as one of a connected agent does.
func (h *A2AGatewayHandler) sharedAgentMessage(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	identity *models.WIFIdentity,
	caller sharing.Caller,
	ap AccessPoint,
	call *accessPointCall,
	agentID string,
	rpcReq a2aprotocol.Request,
	op string,
	isStream bool,
) {
	if rpcReq.TaskID != "" {
		Error(w, r, http.StatusBadRequest, "INVALID_A2A_REQUEST", "a shared agent keeps no tasks; send without taskId")
		return
	}
	input, err := sharedAgentText(rpcReq.Params)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_A2A_REQUEST", err.Error())
		return
	}
	action := cloudagents.Action{
		Context:      contracts.RequestContext{TenantID: tenant, PrincipalID: identity.PrincipalID, ActorID: identity.ActorID},
		ConnectionID: agentID, Operation: op,
	}
	endpoint := "shared-agent:" + agentID
	if err := h.deps.CheckContext(r.Context(), action, rpcReq.ContextID, endpoint); err != nil {
		h.refuseSharedAgentMessage(w, r, tenant, agentID, op, err)
		return
	}
	output, ok := h.runSharedAgentMessage(w, r, tenant, caller, ap, call, agentID, input)
	if !ok {
		return
	}
	action.Dispatch = true
	if err := h.deps.CheckContext(r.Context(), action, rpcReq.ContextID, endpoint); err != nil {
		w.Header().Set("X-Should-Retry", "false") // a repeat would run the agent again
		writeQuotaFailure(w, r, err)
		return
	}
	h.writeSharedAgentMessage(w, r, rpcReq, output, isStream)
}

// sharedAgentText joins the text parts of a message. A shared agent takes text
// only, so any other part refuses the message: none of it is dropped unseen.
func sharedAgentText(params json.RawMessage) (string, error) {
	refused := errors.New("a shared agent accepts text parts only")
	var parsed struct {
		Message struct {
			Parts []map[string]json.RawMessage `json:"parts"`
		} `json:"message"`
	}
	if err := json.Unmarshal(params, &parsed); err != nil {
		return "", refused
	}
	texts := make([]string, 0, len(parsed.Message.Parts))
	for _, part := range parsed.Message.Parts {
		for name := range part {
			if name != "kind" && name != "text" && name != "metadata" {
				return "", refused
			}
		}
		var kind string
		var text *string
		if json.Unmarshal(part["kind"], &kind) != nil || kind != "text" || json.Unmarshal(part["text"], &text) != nil || text == nil {
			return "", refused
		}
		texts = append(texts, *text)
	}
	return strings.Join(texts, "\n"), nil
}

// refuseSharedAgentMessage records and answers a message that was not sent to
// the agent. A message that runs is recorded by the run itself.
func (h *A2AGatewayHandler) refuseSharedAgentMessage(w http.ResponseWriter, r *http.Request, tenant, agentID, op string, refusal error) {
	if h.deps.BeginUsage != nil {
		var usage *usageCapture
		w, r, usage = h.deps.BeginUsage(w, r, tenant, usageledger.PlaneA2A, agentID)
		defer usage.finish()
		usage.agent(cloudagents.ProviderA2A, op)
		usage.set(func(rec *usageledger.Record) {
			rec.Plane = usageledger.PlaneA2A
			rec.Provider = string(cloudagents.ProviderA2A)
			rec.ModelID = agentID
			rec.ResourceID = agentID
		})
		usage.markNotSent()
		usage.noteError(refusal)
	}
	writeQuotaFailure(w, r, refusal)
}

// runSharedAgentMessage runs the agent once with the input and returns its text.
// When it returns false it has written the failure.
func (h *A2AGatewayHandler) runSharedAgentMessage(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	ap AccessPoint,
	call *accessPointCall,
	agentID, input string,
) (string, bool) {
	payload, err := json.Marshal(map[string]string{"input": input})
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "A2A_ENCODE_ERROR", "failed to encode the agent input")
		return "", false
	}
	buf := newA2ABufferedResponseWriter(a2aprotocol.MaxRequestBytes)
	inner := r.Clone(r.Context())
	inner.Body = io.NopCloser(bytes.NewReader(payload))
	inner.ContentLength = int64(len(payload))
	h.deps.ExecuteSharedAgent(buf, inner, tenant, caller, agentID, payload, &ap, call)
	if buf.status >= 400 {
		copyCapturedHeaders(w.Header(), buf.header)
		w.WriteHeader(buf.status)
		_, _ = w.Write(buf.body.Bytes())
		return "", false
	}
	var out SharedAgentInvokeResponse
	if err := json.Unmarshal(buf.body.Bytes(), &out); err != nil || out.AgentID == "" {
		w.Header().Set("X-Should-Retry", "false") // the agent has run
		Error(w, r, http.StatusBadGateway, "A2A_INVALID_RESPONSE", "the answer of the shared agent cannot be read")
		return "", false
	}
	return out.Output, true
}

// writeSharedAgentMessage writes the agent's text as an A2A Message, as one JSON
// answer or as a stream of one event.
func (h *A2AGatewayHandler) writeSharedAgentMessage(w http.ResponseWriter, r *http.Request, rpcReq a2aprotocol.Request, output string, isStream bool) {
	fail := func(status int, code, message string) {
		w.Header().Set("X-Should-Retry", "false") // the agent has run
		Error(w, r, status, code, message)
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		fail(http.StatusInternalServerError, "A2A_ENCODE_ERROR", "failed to encode A2A response")
		return
	}
	result := map[string]any{
		"kind":      "message",
		"role":      "agent",
		"messageId": "msg-" + hex.EncodeToString(id[:]),
		"parts":     []map[string]string{{"kind": "text", "text": output}},
	}
	if rpcReq.ContextID != "" {
		result["contextId"] = rpcReq.ContextID
	}
	envelope := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(rpcReq.ID), "result": result}
	if !isStream {
		JSON(w, http.StatusOK, envelope)
		return
	}
	frame, err := json.Marshal(envelope)
	if err != nil {
		fail(http.StatusInternalServerError, "A2A_ENCODE_ERROR", "failed to encode A2A response")
		return
	}
	payload, err := sse.AppendEvent(nil, sse.Event{Data: frame})
	if err != nil {
		fail(http.StatusInternalServerError, "A2A_ENCODE_ERROR", "failed to encode A2A response")
		return
	}
	if err := a2aprotocol.ValidateTaskStreamContext(r.Context(), bytes.NewReader(payload), a2aprotocol.StreamOptions{
		MaxBytes:    h.maxStreamBytes(),
		MaxEvents:   h.maxStreamEvents(),
		MaxDuration: h.maxStreamDuration(),
		RequestID:   rpcReq.ID,
		Now:         h.now,
		Messages:    true,
	}); err != nil {
		fail(http.StatusBadGateway, "A2A_STREAM_INVALID", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

// a2aAgentCardV03 is the A2A 0.3 card of one agent. It is kept apart from
// a2aprotocol.AgentCard, which the access point's agent.json listing uses.
type a2aAgentCardV03 struct {
	ProtocolVersion    string            `json:"protocolVersion"`
	Name               string            `json:"name"`
	Description        string            `json:"description"`
	URL                string            `json:"url"`
	PreferredTransport string            `json:"preferredTransport"`
	Version            string            `json:"version"`
	Capabilities       a2aCapabilitiesV3 `json:"capabilities"`
	DefaultInputModes  []string          `json:"defaultInputModes"`
	DefaultOutputModes []string          `json:"defaultOutputModes"`
	Skills             []a2aSkillV03     `json:"skills"`
}

type a2aCapabilitiesV3 struct {
	Streaming         bool `json:"streaming"`
	PushNotifications bool `json:"pushNotifications"`
}

// a2aSkillV03 is one skill of a 0.3 card, where every member is required.
type a2aSkillV03 struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// GetAgentCardV03 serves GET /ap/{apid}/a2a/{agent}/.well-known/agent-card.json,
// the card an A2A 0.3 client reads to call one agent. It shows only an agent the
// caller sees in the access point's listing; a hidden agent and a missing one
// get the same answer.
func (h *A2AGatewayHandler) GetAgentCardV03(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.deps.AdmitAccessPoint == nil || h.deps.SharingCaller == nil {
		Error(w, r, http.StatusServiceUnavailable, "A2A_UNAVAILABLE", "A2A gateway unavailable")
		return
	}
	if h.deps.IsDraining != nil && h.deps.IsDraining() {
		Error(w, r, http.StatusServiceUnavailable, "DRAINING", "server is draining")
		return
	}
	ap, skills, ok := h.visibleA2ASkills(w, r)
	if !ok {
		return
	}
	agent := strings.TrimSpace(chi.URLParam(r, "agent"))
	i := slices.IndexFunc(skills, func(s a2aprotocol.AgentSkill) bool { return s.ID == agent })
	if i < 0 {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}
	card, err := h.agentCardV03(r, ap.ID, skills[i])
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "A2A_CARD_INVALID", "failed to assemble valid AgentCard")
		return
	}
	JSON(w, http.StatusOK, card)
}

// agentCardV03 builds the 0.3 card of one visible skill. The public URL, the
// access point ID and the skill pass the same checks as in agent.json.
func (h *A2AGatewayHandler) agentCardV03(r *http.Request, apID string, skill a2aprotocol.AgentSkill) (a2aAgentCardV03, error) {
	allowLoopback := h.allowLoopback()
	listing, err := a2aprotocol.BuildAccessPointCardWith(h.resolvePublicURL(r, allowLoopback), apID, []a2aprotocol.AgentSkill{skill}, allowLoopback)
	if err != nil {
		return a2aAgentCardV03{}, err
	}
	checked := listing.Skills[0]
	description := checked.Description
	if description == "" {
		description = "AIPlex agent " + checked.ID
	}
	return a2aAgentCardV03{
		ProtocolVersion:    "0.3.0",
		Name:               checked.Name,
		Description:        description,
		URL:                listing.URL + "/" + url.PathEscape(checked.ID),
		PreferredTransport: "JSONRPC",
		Version:            "1.0.0",
		Capabilities:       a2aCapabilitiesV3{Streaming: true},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills: []a2aSkillV03{{
			ID:          checked.ID,
			Name:        checked.Name,
			Description: description,
			Tags:        append([]string{}, checked.Tags...),
		}},
	}, nil
}
