package toolexec

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

const maxInitializeBytes = 64 << 10

var errHandshake = errors.New("upstream MCP session could not be established")

// operationSession runs after authorization and admission but before claiming
// dispatch. A failed handshake cannot have sent the user's tool invocation.
// All phases share the pinned transport, authority checks and caller deadline.
func (g *Gateway) operationSession(ctx context.Context, w http.ResponseWriter, incoming string, sampling bool) (string, func(), bool) {
	if g.connection.Mode != IsolatedSession {
		return incoming, func() {}, true
	}
	id, err := g.initialize(ctx, sampling)
	if err == nil {
		err = g.notifyInitialized(ctx, id)
	}
	closeSession := func() {
		if id == "" {
			return
		}
		// Cleanup can outlive a disconnection, never the authorization fence.
		// Its outcome cannot change the tool's settlement.
		cleanup, cancel := execution.CleanupContext(ctx, time.Second)
		defer cancel()
		credential, resp, failure := g.sendWithSession(cleanup, http.MethodDelete, nil, false, id)
		if failure == nil {
			g.unauthorized(cleanup, resp, credential)
			_ = resp.Body.Close()
		}
	}
	if err == nil {
		return id, closeSession, true
	}
	closeSession()
	g.observeResult(ctx, execution.Result{NotSent: true, Err: err})
	if execution.CallerGone(ctx) {
		return "", nil, false
	}
	var status *execution.StatusError
	if errors.As(err, &status) {
		executionDispatchError(w, err, "tool authorization changed", "not_sent")
	} else if _, ok := err.(errCredential); ok {
		writeToolDispatchOutcomeError(w, http.StatusServiceUnavailable, "CREDENTIAL_UNAVAILABLE", "operator tool credential unavailable", "not_sent")
	} else {
		writeToolDispatchOutcomeError(w, http.StatusBadGateway, "UPSTREAM_SESSION_FAILED", errHandshake.Error(), "not_sent")
	}
	return "", nil, false
}

// initialize returns an unambiguous server-issued ID even on a malformed
// InitializeResult so the caller can still release the short-lived session.
// The sampling capability is declared only when sampling is true.
func (g *Gateway) initialize(ctx context.Context, sampling bool) (string, error) {
	capabilities := `{}`
	if sampling {
		capabilities = `{"sampling":{}}`
	}
	rpcID := json.RawMessage(`"` + rand.Text() + `"`)
	body := []byte(`{"jsonrpc":"2.0","id":` + string(rpcID) + `,"method":"initialize","params":{"protocolVersion":"` + isolatedProtocolVersion + `","capabilities":` + capabilities + `,"clientInfo":{"name":"aiplex","version":"1"}}}`)
	credential, resp, failure := g.sendWithSession(ctx, http.MethodPost, body, false, "")
	if failure != nil {
		return "", failure.err
	}
	defer func() { _ = resp.Body.Close() }()
	g.unauthorized(ctx, resp, credential)
	ids := resp.Header.Values("MCP-Session-Id")
	if resp.StatusCode != http.StatusOK || len(ids) != 1 || !validSessionID(ids[0]) || strings.Contains(ids[0], ",") {
		return "", errHandshake
	}
	id := ids[0]
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInitializeBytes+1))
	if err != nil {
		return id, err
	}
	if len(data) > maxInitializeBytes || !validInitializeResponse(resp.Header, data, rpcID) {
		return id, errHandshake
	}
	return id, nil
}

func validInitializeResponse(header http.Header, data []byte, rpcID json.RawMessage) bool {
	media, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || len(header.Values("Content-Type")) != 1 {
		return false
	}
	switch media {
	case "application/json":
		err = ValidateResponse(data, rpcID)
	case "text/event-stream":
		data, err = streamTerminal(data, rpcID)
	default:
		return false
	}
	if err != nil {
		return false
	}
	var envelope struct {
		Result map[string]json.RawMessage `json:"result"`
	}
	var version string
	var capabilities, tools, serverInfo map[string]json.RawMessage
	var name, serverVersion string
	return json.Unmarshal(data, &envelope) == nil &&
		json.Unmarshal(envelope.Result["protocolVersion"], &version) == nil && version == isolatedProtocolVersion &&
		json.Unmarshal(envelope.Result["capabilities"], &capabilities) == nil &&
		json.Unmarshal(capabilities["tools"], &tools) == nil && tools != nil &&
		json.Unmarshal(envelope.Result["serverInfo"], &serverInfo) == nil &&
		json.Unmarshal(serverInfo["name"], &name) == nil && name != "" &&
		json.Unmarshal(serverInfo["version"], &serverVersion) == nil && serverVersion != ""
}

func (g *Gateway) notifyInitialized(ctx context.Context, id string) error {
	body := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	credential, resp, failure := g.sendWithSession(ctx, http.MethodPost, body, false, id)
	if failure != nil {
		return failure.err
	}
	defer func() { _ = resp.Body.Close() }()
	g.unauthorized(ctx, resp, credential)
	if resp.StatusCode != http.StatusAccepted || !sameIsolatedSession(resp.Header, id) {
		return errHandshake
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1))
	if err == nil && len(data) != 0 {
		err = errHandshake
	}
	return err
}

func sameIsolatedSession(h http.Header, id string) bool {
	ids := h.Values("MCP-Session-Id")
	return id != "" && (len(ids) == 0 || (len(ids) == 1 && ids[0] == id))
}
