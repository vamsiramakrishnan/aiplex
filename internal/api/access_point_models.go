package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Client wire protocols served under /ap/{id}. Each lists the model-surface
// protocols that speak it natively; the existing client facade
// (clientNativePath) maps the client path onto the surface's native path, so
// new providers that reuse a surface protocol need no change here.
const (
	WireOpenAIChat        = "openai-chat-completions"
	WireOpenAICompletions = "openai-completions"
	WireOpenAIResponses   = "openai-responses"
	WireAnthropic         = "anthropic-messages"
	WireGenAI             = "google-genai"
	WireBusinessAICode    = "google-businessaicode"
	WireCloudCodePA       = "google-cloudcode-pa"
	// Bedrock Runtime native paths: the model is the path segment.
	WireBedrockConverse = "bedrock-converse"
	WireBedrockInvoke   = "bedrock-invoke"
	// WebSocket sessions. The model is selected at connect time by the
	// ?model= query parameter (the Realtime API's own selector; for Live it is
	// the access point's routing selector and must equal setup.model).
	WireOpenAIRealtime = "openai-realtime"
	WireGeminiLive     = "google-live"
)

// geminiLivePath is the Vertex Live (BidiGenerateContent) WebSocket path.
const geminiLivePath = "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent"

var genaiPlatformClientPath = regexp.MustCompile(`^/v1(?:beta1)?/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/publishers/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/models/([A-Za-z0-9._@-]+):(generateContent|streamGenerateContent|countTokens|embedContent|batchEmbedContents)$`)

type accessPointWire struct {
	ID       string
	Path     string
	Surfaces []string
}

var accessPointWires = []accessPointWire{
	{WireOpenAIChat, "/v1/chat/completions", []string{clientplex.OpenAIChat}},
	{WireOpenAICompletions, "/v1/completions", []string{clientplex.OpenAIChat}},
	{WireOpenAIResponses, "/v1/responses", []string{clientplex.Responses}},
	{WireAnthropic, "/v1/messages", []string{clientplex.Messages}},
	{WireGenAI, "/v1beta/models/{model}:{method}", []string{clientplex.GenAI, modelapi.ProtocolBusinessAICode, modelapi.ProtocolCloudCodePA}},
	{WireBusinessAICode, "/v1beta/projects/{project}/locations/{location}:generateContent", []string{modelapi.ProtocolBusinessAICode}},
	{WireCloudCodePA, "/v1internal:{method}", []string{modelapi.ProtocolCloudCodePA}},
	{WireBedrockConverse, "/model/{model}/converse[-stream]", []string{modelapi.ProtocolBedrockConverse}},
	{WireBedrockInvoke, "/model/{model}/invoke[-with-response-stream]", []string{modelapi.ProtocolBedrockInvoke}},
	{WireOpenAIRealtime, "/v1/realtime?model={model} (WebSocket)", []string{modelapi.ProtocolOpenAIRealtime}},
	{WireGeminiLive, geminiLivePath + "?model={model} (WebSocket)", []string{clientplex.GenAI}},
	// Text and utility wires (client_gateway_utility.go).
	{WireOpenAIEmbeddings, "/v1/embeddings", []string{modelapi.ProtocolOpenAIEmbeddings}},
	{WireOpenAIModerations, "/v1/moderations", []string{modelapi.ProtocolOpenAIModerations}},
}

func init() { accessPointWires = append(accessPointWires, accessPointMediaWires()...) }

// accessPointWebSocket reports the session wires, which carry no body and
// are upgraded by the native gateway.
func accessPointWebSocket(protocol string) bool {
	return protocol == WireOpenAIRealtime || protocol == WireGeminiLive
}

// bedrockErrorType is the AWS error type (X-Amzn-ErrorType) for a status.
func bedrockErrorType(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "AccessDeniedException"
	case status == http.StatusNotFound:
		return "ResourceNotFoundException"
	case status == http.StatusRequestTimeout:
		return "RequestTimeoutException"
	case status == http.StatusTooManyRequests:
		return "ThrottlingException"
	case status == http.StatusServiceUnavailable:
		return "ServiceUnavailableException"
	case status >= 500:
		return "InternalServerException"
	}
	return "ValidationException"
}

// accessPointWireProtocols lists the wire protocols that reach a surface.
func accessPointWireProtocols(surfaceProtocol string) []string {
	var out []string
	for _, wire := range accessPointWires {
		for _, s := range wire.Surfaces {
			if s == surfaceProtocol {
				out = append(out, wire.ID)
			}
		}
	}
	return out
}

func accessPointWirePath(id string) string {
	for _, wire := range accessPointWires {
		if wire.ID == id {
			return wire.Path
		}
	}
	return ""
}

func (h *ConnectedHandler) moduleEnabled(name string) bool {
	return h.EnabledModules == nil || h.EnabledModules[name]
}

func readCloser(b []byte) io.ReadCloser { return execution.ReadOnce(bytes.NewReader(b)) }

// replacedBody is the body of a request that takes the place of another. The gateway closes
// it once the provider has answered, and nothing needs the content of the original then.
type replacedBody struct {
	io.ReadCloser
	original io.Closer
}

func (b replacedBody) Close() error {
	_ = b.ReadCloser.Close()
	return b.original.Close()
}

// ── protocol-native errors ────────────────────────────────────────────────

func openAIErrorType(status int) string {
	switch {
	case status == 401:
		return "authentication_error"
	case status == 403:
		return "permission_error"
	case status == 404:
		return "not_found_error"
	case status == 429:
		return "rate_limit_error"
	case status >= 500:
		return "server_error"
	}
	return "invalid_request_error"
}

func anthropicErrorType(status int) string {
	switch {
	case status == 401:
		return "authentication_error"
	case status == 403:
		return "permission_error"
	case status == 404:
		return "not_found_error"
	case status == 408:
		return "timeout_error"
	case status == 413:
		return "request_too_large"
	case status == 429:
		return "rate_limit_error"
	case status >= 500:
		return "api_error"
	}
	return "invalid_request_error"
}

func googleErrorStatus(status int) string {
	switch status {
	case 400, 413, 415:
		return "INVALID_ARGUMENT"
	case 401:
		return "UNAUTHENTICATED"
	case 403:
		return "PERMISSION_DENIED"
	case 404:
		return "NOT_FOUND"
	case 409:
		return "ABORTED"
	case 429:
		return "RESOURCE_EXHAUSTED"
	case 501:
		return "UNIMPLEMENTED"
	case 503:
		return "UNAVAILABLE"
	case 408, 504:
		return "DEADLINE_EXCEEDED"
	}
	if status >= 500 {
		return "INTERNAL"
	}
	return "FAILED_PRECONDITION"
}

// nativeErrorMeta carries optional machine-readable details rendered into a
// protocol-native error body on /ap/* endpoints. Values are bounded strings so
// they fit protobuf map<string,string> in google.rpc.ErrorInfo.metadata.
type nativeErrorMeta struct {
	TopUpURL   string
	BudgetID   string
	Remaining  string
	Reservation string
	ShouldRetry string // the X-Should-Retry header
	Details    map[string]string
}

func nativeErrorBodyWithTopUp(protocol string, status int, code, message, topUpURL string) []byte {
	return nativeErrorBodyWithMeta(protocol, status, code, message, nativeErrorMeta{TopUpURL: topUpURL})
}

// nativeErrorBodyWithMeta renders one error in a wire protocol's own shape,
// attaching optional structured details and self-service top-up metadata.
func nativeErrorBodyWithMeta(protocol string, status int, code, message string, meta nativeErrorMeta) []byte {
	var value map[string]any
	switch protocol {
	case WireAnthropic:
		value = map[string]any{"type": "error", "error": map[string]any{"type": anthropicErrorType(status), "message": message}}
	case WireGenAI, WireGeminiLive, WireBusinessAICode, WireCloudCodePA:
		value = map[string]any{"error": map[string]any{"code": status, "message": message, "status": googleErrorStatus(status)}}
	case WireBedrockConverse, WireBedrockInvoke:
		// AWS JSON protocol error: {"message"} plus the X-Amzn-ErrorType header.
		value = map[string]any{"message": message}
	default:
		errType := openAIErrorType(status)
		errCode := strings.ToLower(code)
		if nonRetryableQuotaExhaustion(status, code) {
			errType = "insufficient_quota"
			errCode = "insufficient_quota"
		}
		value = map[string]any{"error": map[string]any{"message": message, "type": errType, "param": nil, "code": errCode}}
	}
	if structuredCode(code) || (strings.EqualFold(code, "CREDENTIAL_UNAVAILABLE") && len(meta.Details) > 0) {
		// Refusals carry their stable code in each protocol's own place for a
		// machine-readable reason.
		switch protocol {
		case WireAnthropic:
			errMap := value["error"].(map[string]any)
			errMap["code"] = strings.ToLower(code)
			attachNativeDetailFields(errMap, meta.Details)
		case WireGenAI, WireGeminiLive, WireBusinessAICode, WireCloudCodePA:
			errorInfo := map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": code, "domain": "aiplex"}
			infoMeta := buildGoogleErrorInfoMetadata(status, code, meta)
			if len(infoMeta) > 0 {
				errorInfo["metadata"] = infoMeta
			}
			value["error"].(map[string]any)["details"] = []any{errorInfo}
		case WireBedrockConverse, WireBedrockInvoke:
			if !capacityCode(code) || len(meta.Details) > 0 {
				value["code"] = strings.ToLower(code)
				attachNativeDetailFields(value, meta.Details)
			}
		default:
			if errMap, _ := value["error"].(map[string]any); errMap != nil {
				attachNativeDetailFields(errMap, meta.Details)
			}
		}
	}
	if status == http.StatusTooManyRequests {
		attachTopUpURL(value, protocol, code, meta.TopUpURL)
	}
	body, _ := json.Marshal(value)
	return body
}

func buildGoogleErrorInfoMetadata(status int, code string, meta nativeErrorMeta) map[string]any {
	out := map[string]any{}
	if nonRetryableQuotaExhaustion(status, code) {
		out["retryable"] = "false"
		if meta.BudgetID != "" {
			out["budget_id"] = meta.BudgetID
		}
		if meta.Remaining != "" {
			out["remaining"] = meta.Remaining
		}
		if meta.Reservation != "" {
			out["reservation"] = meta.Reservation
		}
	}
	if delegatedOAuthCode(code) {
		out["retryable"] = "false"
	}
	if trafficControlCode(code) {
		out["retryable"] = "true"
	}
	if meta.ShouldRetry != "" {
		out["retryable"] = meta.ShouldRetry
	}
	for _, key := range []string{"reason", "oauth_profile_ref", "authorize_path", "status_path", "identity_ref", "reauth_cause"} {
		if v := meta.Details[key]; v != "" {
			out[key] = v
		}
	}
	if delegatedOAuthCode(code) && meta.Details["reason"] == identityplex.OAuthReasonSessionPolicy {
		out["reauth_cause"] = "session_policy"
	}
	return out
}

func attachNativeDetailFields(dst map[string]any, details map[string]string) {
	for _, key := range []string{"reason", "oauth_profile_ref", "authorize_path"} {
		if v := details[key]; v != "" {
			dst[key] = v
		}
	}
}

func extractSafeNativeDetails(raw map[string]any) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, key := range []string{"reason", "oauth_profile_ref", "authorize_path", "status_path", "identity_ref", "reauth_cause"} {
		if s, ok := raw[key].(string); ok {
			if cleaned := boundedPrintable(s, 512); cleaned != "" {
				out[key] = cleaned
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func attachTopUpURL(value map[string]any, protocol, code, topUpURL string) {
	topUpURL = sanitizeSelfServiceTopUpURL(topUpURL)
	if topUpURL == "" {
		return
	}
	switch protocol {
	case WireAnthropic:
		if errMap, _ := value["error"].(map[string]any); errMap != nil {
			errMap["self_service_topup_url"] = topUpURL
		}
	case WireGenAI, WireGeminiLive, WireBusinessAICode, WireCloudCodePA:
		errMap, _ := value["error"].(map[string]any)
		if errMap == nil {
			return
		}
		details, _ := errMap["details"].([]any)
		if len(details) == 0 {
			errMap["details"] = []any{map[string]any{
				"@type":    "type.googleapis.com/google.rpc.ErrorInfo",
				"reason":   code,
				"domain":   "aiplex",
				"metadata": map[string]any{"self_service_topup_url": topUpURL},
			}}
			return
		}
		if info, _ := details[0].(map[string]any); info != nil {
			meta, _ := info["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
				info["metadata"] = meta
			}
			meta["self_service_topup_url"] = topUpURL
		}
	case WireBedrockConverse, WireBedrockInvoke:
		value["self_service_topup_url"] = topUpURL
	default:
		if errMap, _ := value["error"].(map[string]any); errMap != nil {
			errMap["self_service_topup_url"] = topUpURL
		}
	}
}

// hookCode reports a request-hook refusal code (HOOK_DENIED and friends).
func hookCode(code string) bool { return strings.HasPrefix(strings.ToUpper(code), "HOOK_") }

func quotaCode(code string) bool { return strings.HasPrefix(strings.ToUpper(code), "QUOTA_") }

func capacityCode(code string) bool { return strings.HasPrefix(strings.ToUpper(code), "CAPACITY_") }

func delegatedOAuthCode(code string) bool {
	return strings.EqualFold(code, "DELEGATED_OAUTH_REQUIRED")
}

func trafficControlCode(code string) bool {
	return strings.EqualFold(code, "SERVER_OVERLOADED") || strings.EqualFold(code, "RATE_LIMITED") || strings.EqualFold(code, CodeRequestBodyTimeout)
}

// upstreamCode reports a failed upstream call: the code tells the caller whether a
// repeat can run and be billed twice.
func upstreamCode(code string) bool { return strings.HasPrefix(strings.ToUpper(code), "UPSTREAM_") }

// structuredCode reports a refusal whose code every protocol carries in a place of
// its own.
func structuredCode(code string) bool {
	return hookCode(code) || policyCode(code) || quotaCode(code) || capacityCode(code) ||
		delegatedOAuthCode(code) || trafficControlCode(code) || upstreamCode(code)
}

func nonRetryableQuotaExhaustion(status int, code string) bool {
	return status == http.StatusTooManyRequests && strings.EqualFold(code, "QUOTA_BUDGET_EXHAUSTED")
}

// InferAccessPointWireProtocol infers the native wire error protocol from an
// /ap/{apid}/... request path without inspecting the request body, so root
// middleware (rate limiting, load shedding) can emit protocol-native errors.
// Returns "" for non-model /ap paths or non-/ap routes.
func InferAccessPointWireProtocol(path string) string {
	if !strings.HasPrefix(path, "/ap/") {
		return ""
	}
	rest := strings.TrimPrefix(path, "/ap/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash+1 >= len(rest) {
		return ""
	}
	local := rest[slash:]
	switch {
	case strings.HasPrefix(local, "/v1internal:"):
		return WireBusinessAICode
	case strings.HasPrefix(local, "/v1beta/"), strings.HasPrefix(local, "/v1alpha/"),
		strings.HasPrefix(local, "/v1/projects/"), strings.HasPrefix(local, "/v1/publishers/"),
		strings.HasPrefix(local, "/ws/google.ai.generativelanguage."):
		return WireGenAI
	case strings.HasPrefix(local, "/v1/messages"):
		return WireAnthropic
	case strings.HasPrefix(local, "/model/") && (strings.HasSuffix(local, "/converse") || strings.HasSuffix(local, "/converse-stream")):
		return WireBedrockConverse
	case strings.HasPrefix(local, "/model/") && (strings.HasSuffix(local, "/invoke") || strings.HasSuffix(local, "/invoke-with-response-stream")):
		return WireBedrockInvoke
	case strings.HasPrefix(local, "/v1/chat/"), strings.HasPrefix(local, "/v1/responses"),
		strings.HasPrefix(local, "/v1/embeddings"), strings.HasPrefix(local, "/v1/realtime"),
		strings.HasPrefix(local, "/v1/batches"), strings.HasPrefix(local, "/v1/files"),
		strings.HasPrefix(local, "/v1/models"), strings.HasPrefix(local, "/v1/images/"),
		strings.HasPrefix(local, "/v1/audio/"), strings.HasPrefix(local, "/v1/moderations"):
		return WireOpenAIChat
	default:
		return ""
	}
}

// WriteNativeAccessPointError writes a protocol-native JSON error for an
// /ap/{apid}/... model path when recognized, returning true. Callers fall back
// to the standard AIPlex JSON error envelope when it returns false.
func WriteNativeAccessPointError(w http.ResponseWriter, path string, status int, code, message string, details map[string]string) bool {
	protocol := InferAccessPointWireProtocol(path)
	if protocol == "" {
		return false
	}
	errorcode.Set(w.Header(), code)
	writeNativeErrorWithDetails(w, protocol, status, code, message, details)
	return true
}

// writeNativeError renders one refusal in a wire protocol's own shape. It
// writes the body and status only; the producer of the refusal marks it with
// X-Aiplex-Error-Code (refuseNative), because only the producer knows the
// refusal is AIPlex's own and not a provider's error.
func writeNativeError(w http.ResponseWriter, protocol string, status int, code, message string) {
	writeNativeErrorWithDetails(w, protocol, status, code, message, nil)
}

func writeNativeErrorWithDetails(w http.ResponseWriter, protocol string, status int, code, message string, details map[string]string) {
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if nonRetryableQuotaExhaustion(status, code) {
		w.Header().Set("X-Should-Retry", "false")
	}
	if protocol == WireBedrockConverse || protocol == WireBedrockInvoke {
		errType := bedrockErrorType(status)
		if nonRetryableQuotaExhaustion(status, code) {
			errType = "ServiceQuotaExceededException"
		}
		w.Header().Set("X-Amzn-ErrorType", errType)
	}
	meta := nativeErrorMeta{
		TopUpURL:    w.Header().Get("X-Aiplex-Top-Up-URL"),
		BudgetID:    w.Header().Get("X-Aiplex-Budget-ID"),
		Remaining:   w.Header().Get("X-Aiplex-Remaining"),
		Reservation: w.Header().Get("X-Aiplex-Reservation"),
		ShouldRetry: w.Header().Get("X-Should-Retry"),
		Details:     details,
	}
	w.WriteHeader(status)
	_, _ = w.Write(nativeErrorBodyWithMeta(protocol, status, code, message, meta))
}

// refuseNative is writeNativeError for a refusal AIPlex produces itself: it
// also marks the response with the refusal's code (pkg/errorcode).
func refuseNative(w http.ResponseWriter, protocol string, status int, code, message string) {
	errorcode.Set(w.Header(), code)
	writeNativeError(w, protocol, status, code, message)
}

func modelErrorWriter(protocol string) accessPointErrorWriter {
	return func(w http.ResponseWriter, _ *http.Request, status int, code, message string) {
		refuseNative(w, protocol, status, code, message)
	}
}

// nativeErrorWriter passes successful and streaming responses through
// untouched. Error responses produced by AIPlex itself (its JSON API errors
// and the gateways' plain-text refusals) are re-rendered in the calling
// protocol's error shape; provider error bodies pass through unchanged.
type nativeErrorWriter struct {
	http.ResponseWriter
	protocol  string
	call      *accessPointCall // set when the refusal can be explained
	status    int
	wrote     bool
	buffering bool
	overflow  bool
	buf       bytes.Buffer
}

const nativeErrorBuffer = 1 << 20

func (w *nativeErrorWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.wrote = true
	// A provider may return plain text or a JSON shape identical to our
	// budget error. Only locally produced refusals carry this marker.
	if status == http.StatusTooManyRequests && w.Header().Get(errorcode.Header) == "" {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if status >= 400 {
		w.buffering, w.status = true, status
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *nativeErrorWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if !w.buffering {
		return w.ResponseWriter.Write(b)
	}
	if !w.overflow && w.buf.Len()+len(b) <= nativeErrorBuffer {
		return w.buf.Write(b)
	}
	if !w.overflow {
		w.overflow = true
		w.ResponseWriter.WriteHeader(w.status)
		if _, err := w.ResponseWriter.Write(w.buf.Bytes()); err != nil {
			return 0, err
		}
		w.buf.Reset()
	}
	return w.ResponseWriter.Write(b)
}

// Hijack lets a WebSocket session upgrade through the writer. Errors before
// the upgrade are still re-rendered; after it the connection is the session's.
func (w *nativeErrorWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok || w.wrote {
		return nil, nil, fmt.Errorf("response does not support hijacking")
	}
	w.wrote = true
	return hijacker.Hijack()
}

func (w *nativeErrorWriter) Flush() { _ = w.FlushError() }

func (w *nativeErrorWriter) FlushError() error {
	if w.buffering {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// aiplexError recognises an error this server produced, as opposed to a
// provider error body relayed from upstream.
func aiplexError(contentType string, body []byte) (code, message string, ok bool) {
	code, message, _, ok = aiplexErrorWithDetails(contentType, body)
	return code, message, ok
}

// maxPlainErrorBytes bounds an error in plain text, which can also come from a
// provider. AIPlex's own fit: the longest is a budget's refusal, with the 512
// characters that an administrator wrote, the budget's name and the explanation.
const maxPlainErrorBytes = 4096

func aiplexErrorWithDetails(contentType string, body []byte) (code, message string, details map[string]any, ok bool) {
	media := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if media == "text/plain" {
		return "", truncateUTF8Bytes(strings.TrimSpace(string(body)), maxPlainErrorBytes), nil, true
	}
	if media != "application/json" {
		return "", "", nil, false
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(body, &probe) != nil {
		return "", "", nil, false
	}
	if _, upstreamShape := probe["error"]; upstreamShape {
		return "", "", nil, false
	}
	if json.Unmarshal(probe["code"], &code) != nil || json.Unmarshal(probe["message"], &message) != nil || code == "" {
		return "", "", nil, false
	}
	for key, rawVal := range probe {
		switch key {
		case "code", "message", "request_id", "trace_id":
		case "details":
			var d map[string]any
			if len(rawVal) > 0 && string(rawVal) != "null" {
				if json.Unmarshal(rawVal, &d) != nil {
					return "", "", nil, false
				}
				details = d
			}
		case "dispatch":
			var s string
			if json.Unmarshal(rawVal, &s) != nil || s == "" {
				return "", "", nil, false
			}
		case "may_still_be_running", "automatic_retry":
			var b bool
			if json.Unmarshal(rawVal, &b) != nil {
				return "", "", nil, false
			}
		default:
			return "", "", nil, false
		}
	}
	return code, message, details, true
}

func aiplexToolDispatchMeta(contentType string, body []byte) (dispatch string, mayStillBeRunning, automaticRetry *bool) {
	if _, _, ok := aiplexError(contentType, body); !ok {
		return "", nil, nil
	}
	var meta struct {
		Dispatch          string `json:"dispatch"`
		MayStillBeRunning *bool  `json:"may_still_be_running"`
		AutomaticRetry    *bool  `json:"automatic_retry"`
	}
	if json.Unmarshal(body, &meta) != nil {
		return "", nil, nil
	}
	return meta.Dispatch, meta.MayStillBeRunning, meta.AutomaticRetry
}

func (w *nativeErrorWriter) finish() {
	if !w.buffering || w.overflow {
		return
	}
	if code, message, rawDetails, ok := aiplexErrorWithDetails(w.Header().Get("Content-Type"), w.buf.Bytes()); ok {
		if hdrCode := strings.TrimSpace(w.Header().Get("X-Aiplex-Error-Code")); code == "" && structuredCode(hdrCode) {
			code = hdrCode
		}
		if code == "" {
			code = googleErrorStatus(w.status)
		}
		w.Header().Del("X-Content-Type-Options")
		if w.status == http.StatusForbidden && w.call != nil && w.call.missingGrant != "" {
			// The access point admitted this caller, but a model grant is
			// missing: say which, and how to add it.
			code, message = "permission_denied", w.call.missingGrant
		}
		writeNativeErrorWithDetails(w.ResponseWriter, w.protocol, w.status, code, message, extractSafeNativeDetails(rawDetails))
		return
	}
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(w.buf.Bytes())
}

// ── model request routing ─────────────────────────────────────────────────

func accessPointLocalPath(r *http.Request) (string, bool) {
	prefix := "/ap/" + chi.URLParam(r, "apid")
	if !strings.HasPrefix(r.URL.Path, prefix+"/") {
		return "", false
	}
	local := strings.TrimPrefix(r.URL.Path, prefix)
	if r.URL.RawPath != "" {
		rawPrefix := prefix + "/model/"
		if !strings.HasPrefix(r.URL.RawPath, rawPrefix) || !bedrockClientPath.MatchString(local) {
			return "", false
		}
		if decoded, err := url.PathUnescape(r.URL.RawPath); err != nil || decoded != r.URL.Path {
			return "", false
		}
	}
	return local, true
}

func bodyModel(data []byte) (string, error) {
	name, _, err := decodeRequestBody(data)
	return name, err
}

// decodeRequestBody is bodyModel for the router: it also returns the body with
// its document.
func decodeRequestBody(data []byte) (string, requestBody, error) {
	body, err := parseRequestBody(data)
	if err != nil {
		return "", requestBody{}, err
	}
	name := body.model()
	if name == "" {
		return "", requestBody{}, fmt.Errorf("request body must name a model")
	}
	return name, body, nil
}

func parseRequestBody(data []byte) (requestBody, error) {
	doc, err := modelapi.ParseJSONDocument(data)
	if err != nil {
		return requestBody{}, fmt.Errorf("request body must be one unambiguous JSON object")
	}
	return requestBody{data: data, doc: doc}, nil
}

// rewriteBodyModel replaces the value of the request's top-level "model"
// string with model and leaves every other byte of the body (key order,
// whitespace, unknown fields, escapes, numbers, nested "model" keys) exactly
// as sent. The body must be one unambiguous JSON object: duplicate keys at any
// level, including a second top-level "model" (also when spelled with
// escapes), are rejected. The response's "model" field is the provider's and
// stays the native name; only the request is rewritten.
func rewriteBodyModel(data []byte, model string) ([]byte, error) {
	body, err := parseRequestBody(data)
	if err != nil {
		return nil, err
	}
	if body, err = body.withModel(model); err != nil {
		return nil, err
	}
	return body.data, nil
}

// accessPointBodyModelWire reports whether a wire carries the model as a
// top-level JSON string field of the request body that can be rewritten in
// place. Multipart image and audio uploads carry it as a form field next to
// file parts and are rewritten by rewriteMultipartAlias instead.
func accessPointBodyModelWire(protocol, contentType string) bool {
	switch protocol {
	case WireOpenAIChat, WireOpenAICompletions, WireOpenAIResponses, WireAnthropic, WireOpenAIEmbeddings, WireCloudCodePA:
		return true
	case WireOpenAIImages, WireOpenAIAudio:
		media, _, _ := mime.ParseMediaType(contentType)
		return media != "multipart/form-data"
	}
	return false
}

// accessPointMultipartModelWire reports whether the request is an image or
// audio upload whose model is the "model" field of a multipart form.
func accessPointMultipartModelWire(protocol, contentType string) bool {
	if protocol != WireOpenAIImages && protocol != WireOpenAIAudio {
		return false
	}
	media, _, _ := mime.ParseMediaType(contentType)
	return media == "multipart/form-data"
}

// accessPointMultipartName reads the model of a multipart upload for every
// request, whether the client used an alias or a native name. The strict
// parser (the one the rewriter and the gateway use) decides, and the standard
// library must read the same model; a body the two read differently, or that
// is outside the strict subset, is refused before anything is forwarded.
func accessPointMultipartName(data []byte, contentType string) (string, error) {
	name, err := modelapi.MultipartModel(bytes.NewReader(data), contentType)
	if err != nil {
		return "", err
	}
	if std, form, err := multipartModel(data, contentType); err != nil || !form || std != name {
		return "", fmt.Errorf("invalid multipart body")
	}
	return name, nil
}

// rewriteMultipartAlias returns the upload with the client-facing model name
// replaced by the native one and every other byte as sent. The body is
// already bounded (the access point reads at most 8 MiB before it routes), so
// the rewritten copy is bounded too; the rewriter itself holds neither a
// part nor the file, wherever the model field sits. The result is checked
// against the standard multipart parser, which the upstream hop uses: the
// field it finds must be the native name, and the length must differ by
// exactly the difference of the two names.
func rewriteMultipartAlias(data []byte, contentType, alias, native string) ([]byte, error) {
	out := bytes.NewBuffer(make([]byte, 0, len(data)+len(native)))
	original, err := modelapi.RewriteMultipartModel(out, bytes.NewReader(data), contentType, native)
	if err != nil {
		return nil, err
	}
	if original != alias || out.Len() != len(data)+len(native)-len(alias) {
		return nil, fmt.Errorf("invalid multipart body")
	}
	if model, form, err := multipartModel(out.Bytes(), contentType); err != nil || !form || model != native {
		return nil, fmt.Errorf("invalid multipart body")
	}
	return out.Bytes(), nil
}

// AccessPointModel serves one client wire protocol. The model name selects
// the access point's route to a saved surface; the request is then handed to
// the existing client facade and managed native handler unchanged.
func (h *ConnectedHandler) AccessPointModel(protocol string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fail := modelErrorWriter(protocol)
		tenant, ap, call, ok := h.accessPointGate(w, r, fail)
		if !ok {
			return
		}
		// The call travels with the request from here on, so every ledger record
		// of it (a refusal before a backend is chosen included) takes its access
		// point, caller kind and tags from the call, in beginUsage.
		callCtx := withRequestKindFingerprints(withAccessPointCall(r.Context(), call), h.Store, tenant)
		if !h.moduleEnabled("llmplex") {
			fail(w, r.WithContext(callCtx), http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
			return
		}
		ctx, release, ok := h.Drain.Acquire(callCtx)
		if !ok {
			w.Header().Set("Retry-After", drainRetryAfterHeader)
			fail(w, r.WithContext(callCtx), http.StatusServiceUnavailable, CodeServerDraining, drainRefusalMessage)
			return
		}
		defer release()
		r = r.WithContext(ctx)
		r = h.captureManagedProcess(r)
		local, ok := accessPointLocalPath(r)
		if !ok {
			fail(w, r, http.StatusBadRequest, "INVALID_PATH", "invalid request path")
			return
		}
		local, deployment, azure := accessPointAzureLocal(local)
		maxBody := h.accessPointMaxModelBodyBytesCached(r.Context(), tenant, ap)
		data, err := readRequestBody(r, maxBody)
		if err != nil || int64(len(data)) > maxBody {
			fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(maxBody))
			return
		}
		var name, method string
		var bodyHasModel bool
		var top requestBody
		switch {
		case protocol == WireGenAI:
			match := genaiClientPath.FindStringSubmatch(local)
			if match == nil {
				if pm := genaiPlatformClientPath.FindStringSubmatch(local); pm != nil && pm[1] != "." && !strings.Contains(pm[1], "..") && pm[2] != "." && !strings.Contains(pm[2], "..") && pm[3] != "." && !strings.Contains(pm[3], "..") {
					name, method = pm[4], pm[5]
					local = "/v1beta/models/" + name + ":" + method
					match = []string{local, name, method}
				}
			}
			if match == nil && genaiBodyModelPath(local) {
				// Developer API creations carry models/{model} in the body.
				name, err = bodyModel(data)
				name = strings.TrimPrefix(name, "models/")
				break
			}
			if match == nil {
				fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported GenAI model operation")
				return
			}
			name, method = match[1], match[2]
		case protocol == WireOpenAIModerations:
			name, err = moderationModelName(data)
		case protocol == WireBedrockConverse || protocol == WireBedrockInvoke:
			match := bedrockClientPath.FindStringSubmatch(local)
			converse := match != nil && strings.HasPrefix(match[2], "converse")
			if match == nil || converse != (protocol == WireBedrockConverse) {
				fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Bedrock Runtime operation")
				return
			}
			name, method = match[1], match[2]
		case accessPointWebSocket(protocol):
			query := r.URL.Query()
			if len(data) != 0 || len(query) != 1 || len(query["model"]) != 1 || query.Get("model") == "" {
				fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", "a WebSocket session is selected by exactly one ?model= query parameter")
				return
			}
			name = query.Get("model")
		case protocol == WireOpenAIImages || protocol == WireOpenAIAudio:
			if accessPointMultipartModelWire(protocol, r.Header.Get("Content-Type")) {
				if len(r.Header.Values("Content-Type")) != 1 {
					err = fmt.Errorf("a multipart request needs exactly one Content-Type header")
				} else {
					name, err = accessPointMultipartName(data, r.Header.Get("Content-Type"))
				}
			} else {
				name, top, err = decodeRequestBody(data)
			}
		case deployment != "":
			// Azure deployment routes name the model in the path.
			name = deployment
			bodyHasModel, err = deploymentBodyModel(data, deployment)
		default:
			name, top, err = decodeRequestBody(data)
		}
		if err != nil {
			fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
			return
		}
		var entry *AccessPointModel
		for i := range ap.Models {
			if ap.Models[i].Name == name {
				entry = &ap.Models[i]
			}
		}
		h.dispatchAccessPointModel(w, r, tenant, ap, call, fail, entry, accessPointClientRequest{protocol: protocol, local: local, deployment: deployment, azure: azure, data: data, name: name, method: method, bodyHasModel: bodyHasModel, top: top})
	}
}

func (h *ConnectedHandler) dispatchAccessPointModel(w http.ResponseWriter, r *http.Request, tenant string, ap AccessPoint, call *accessPointCall, fail accessPointErrorWriter, entry *AccessPointModel, in accessPointClientRequest) {
	if entry == nil {
		// The caller passed the access point's gate, so the refusal is
		// recorded: who asked for what, with the requested name bounded
		// and sanitized because it is caller-controlled text. Requests
		// that fail the gate (unauthenticated, not admitted) write
		// nothing, so they cannot fill the ledger.
		unknownModel(h, w, r, tenant, call, in.name, fail)
		return
	}
	entryMax, read := h.entryBodyLimit(r.Context(), tenant, *entry)
	if int64(len(in.data)) > entryMax {
		fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(entryMax))
		return
	}
	if ap.QoS != nil && h.Quota == nil {
		fail(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}
	if entry.routed() {
		// Routed attempts resolve each backend's effective bridge and wrap
		// responses per attempt inside serveRoutedModel so failover can mix
		// bridged and native backends cleanly.
		h.serveRoutedModel(w, r, tenant, ap, call, *entry, in)
		return
	}
	in.bridge = effectiveBackendBridge(*entry, entry.primary())
	in.surface = read // an unrouted model has one surface, just read
	inner, failure := h.accessPointBackendRequest(r, tenant, call, entry.primary(), in)
	if failure != nil {
		fail(w, r, failure.status, failure.code, failure.message)
		return
	}
	h.serveOneBackend(w, r, inner, tenant, ap, call, *entry, in.protocol, fail)
}

func effectiveBackendBridge(entry AccessPointModel, b routing.Backend) string {
	if b.Bridge != "" {
		return b.Bridge
	}
	return entry.Bridge
}

func validateModelBridgeTarget(s modelapi.Surface, spec bridge.BridgeSpec, native string) error {
	if spec.TargetWire == bridge.WireAnthropic {
		return validateModelBridgeSurface(s, spec.Name, native)
	}
	if err := accessPointWireServes(s, spec.TargetWire, native); err != nil {
		return fmt.Errorf("bridge %q requires target wire %s on surface %q for native model %q: %w", spec.Name, spec.TargetWire, s.ID, native, err)
	}
	return nil
}

func accessPointServedWiresWithBridge(s modelapi.Surface, native, bridgeName string) []string {
	wires := accessPointServedWires(s, native)
	if bridgeName == "" {
		return wires
	}
	spec, ok := bridge.LookupSpec(bridgeName)
	if !ok || validateModelBridgeTarget(s, spec, native) != nil {
		return wires
	}
	if !slices.Contains(wires, spec.SourceWire) {
		wires = append(wires, spec.SourceWire)
	}
	return wires
}

func (h *ConnectedHandler) routedModelServedWires(ctx context.Context, tenant string, entry AccessPointModel) []string {
	backends := entry.allBackends()
	if len(backends) == 0 {
		return nil
	}
	var common []string
	for j, b := range backends {
		connection, err := h.accessPointSurface(ctx, tenant, b.SurfaceRef)
		if err != nil {
			continue
		}
		wires := accessPointServedWiresWithBridge(connection.Surface, b.NativeModel, effectiveBackendBridge(entry, b))
		if j == 0 || common == nil {
			common = append([]string(nil), wires...)
			continue
		}
		common = intersectWires(common, wires)
	}
	return common
}

// modelWires returns the protocols on which the access point serves the model,
// bridges included. backend is the one that describes the model to a caller,
// and s is its surface.
func (h *ConnectedHandler) modelWires(ctx context.Context, tenant string, entry AccessPointModel, backend routing.Backend, s modelapi.Surface) []string {
	var wires []string
	if entry.routed() {
		wires = h.routedModelServedWires(ctx, tenant, entry)
	}
	if len(wires) == 0 {
		wires = accessPointServedWiresWithBridge(s, backend.NativeModel, effectiveBackendBridge(entry, backend))
	}
	return filterAliasServedWires(entry.Name, wires)
}

// intersectWires narrows a private list in place, preserving preference order.
func intersectWires(common, wires []string) []string {
	return slices.DeleteFunc(common, func(w string) bool { return !slices.Contains(wires, w) })
}

func matchModelBridge(bridgeName, clientWire, surfaceProtocol string) bool {
	if bridgeName == "" {
		return false
	}
	spec, ok := bridge.LookupSpec(bridgeName)
	if !ok || spec.SourceWire != clientWire {
		return false
	}
	if spec.TargetWire == bridge.WireAnthropic {
		return surfaceProtocol == clientplex.Messages || surfaceProtocol == clientplex.VertexAnthropic
	}
	return slices.Contains(accessPointWireProtocols(surfaceProtocol), spec.TargetWire)
}

func openAIChatStreamRequested(data []byte) bool {
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil {
		return false
	}
	raw, ok := doc["stream"]
	return ok && bytes.Equal(bytes.TrimSpace(raw), []byte("true"))
}

// Carry the actual translation decision to the response. Re-deriving it
// outside the gateway used to finish translated events after ledger submission.
type bridgeResponseKey struct{}

type bridgeResponsePlan struct {
	name, model string
	stream      bool
}

// accessPointClientRequest is what the access point read from the caller's
// request before choosing a backend.
type accessPointClientRequest struct {
	protocol     string
	local        string // the path below /ap/{id}
	deployment   string // Azure deployment route segment, if any
	azure        bool
	data         []byte // the caller's body
	name         string // the client-facing model name
	method       string // GenAI or Bedrock method from the path
	bodyHasModel bool
	bridge       string // opt-in cross-protocol bridge name
	// top is the caller's body as already parsed. It answers only while data is
	// still that body.
	top requestBody
	// surface is a read of the backend's surface made just before, or nil.
	surface *surfaceRead
}

// backendFailure is a refusal raised while building a backend request.
type backendFailure struct {
	status        int
	code, message string
}

func (h *ConnectedHandler) entryMaxModelBodyBytes(ctx context.Context, tenant string, entry AccessPointModel) int64 {
	limit, _ := h.entryBodyLimit(ctx, tenant, entry)
	return limit
}

// entryBodyLimit is the largest body a surface of the model takes, and the last
// surface read that succeeded, or nil.
func (h *ConnectedHandler) entryBodyLimit(ctx context.Context, tenant string, entry AccessPointModel) (int64, *surfaceRead) {
	var last resources.Record
	var lastRef string
	fallback := h.maxModelBodyBytes()
	var maxBytes int64
	for _, b := range entry.allBackends() {
		lim := fallback
		if conn, record, err := h.readAccessPointSurface(ctx, tenant, b.SurfaceRef); err == nil {
			lim = effectiveSurfaceMaxBody(conn.Surface, fallback)
			last, lastRef = record, b.SurfaceRef
		}
		if lim > maxBytes {
			maxBytes = lim
		}
	}
	if maxBytes <= 0 {
		maxBytes = fallback
	}
	if lastRef == "" {
		return maxBytes, nil
	}
	return maxBytes, &surfaceRead{tenant: tenant, id: lastRef, record: last}
}

func (h *ConnectedHandler) accessPointMaxModelBodyBytes(ctx context.Context, tenant string, ap AccessPoint) int64 {
	fallback := h.maxModelBodyBytes()
	if len(ap.Models) == 0 {
		return fallback
	}
	var maxBytes int64
	for _, entry := range ap.Models {
		if lim := h.entryMaxModelBodyBytes(ctx, tenant, entry); lim > maxBytes {
			maxBytes = lim
		}
	}
	if maxBytes <= 0 {
		return fallback
	}
	return maxBytes
}

// accessPointBackendRequest builds the delegated request that asks one
// backend (a saved surface and its native model name) for the caller's
// request: the model name is rewritten where the wire carries it and every
// other byte is left as sent.
func (h *ConnectedHandler) accessPointBackendRequest(r *http.Request, tenant string, call *accessPointCall, backend routing.Backend, in accessPointClientRequest) (*http.Request, *backendFailure) {
	protocol, data := in.protocol, in.data
	connection, read, err := h.backendSurface(r.Context(), tenant, backend.SurfaceRef, in.surface)
	if err != nil {
		return nil, &backendFailure{http.StatusServiceUnavailable, "SURFACE_UNAVAILABLE", "model surface is unavailable"}
	}
	surfaceMax := effectiveSurfaceMaxBody(connection.Surface, h.maxModelBodyBytes())
	if int64(len(data)) > surfaceMax {
		return nil, &backendFailure{http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(surfaceMax)}
	}
	if matchModelBridge(in.bridge, protocol, connection.Surface.Protocol) {
		spec, _ := bridge.LookupSpec(in.bridge)
		if protocol == WireGenAI && in.method != "generateContent" && in.method != "streamGenerateContent" {
			return nil, &backendFailure{http.StatusBadRequest, "UNSUPPORTED_OPERATION", fmt.Sprintf("bridge %q only supports generateContent and streamGenerateContent, not %q", in.bridge, in.method)}
		}
		rawQuery := r.URL.RawQuery
		var parsedQuery url.Values
		if rawQuery != "" {
			q, qErr := url.ParseQuery(rawQuery)
			if qErr != nil {
				return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", "invalid request query string"}
			}
			if protocol == WireGenAI {
				for k, vals := range q {
					if k != "alt" || len(vals) != 1 || (vals[0] != "json" && vals[0] != "sse") {
						return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("unsupported GenAI query parameter %q", k)}
					}
					if in.method == "generateContent" && vals[0] == "sse" {
						return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", "alt=sse is only valid on streamGenerateContent"}
					}
				}
				q.Del("alt")
				rawQuery = q.Encode()
			}
			parsedQuery = q
		}
		clientStream := openAIChatStreamRequested(data)
		if protocol == WireGenAI {
			clientStream = in.method == "streamGenerateContent"
		}
		injectCache := spec.TargetWire == bridge.WireAnthropic &&
			connection.Surface.PromptCacheInjection != modelapi.PromptCacheInjectionOff &&
			(h.Quota == nil || h.Quota.allowsAnthropicCacheControl(tenant, connection.Surface, backend.NativeModel, clientStream))
		translated, bridgeStream, tErr := bridge.TranslateRequestWithOptions(
			in.bridge,
			backend.NativeModel,
			clientStream,
			data,
			bridge.TranslateOptions{
				PromptCacheInjection: connection.Surface.PromptCacheInjection,
				InjectPromptCache:    injectCache,
			},
		)
		if tErr != nil {
			return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", tErr.Error()}
		}
		targetWire := spec.TargetWire
		rawTargetPath := "/v1/messages"
		switch spec.TargetWire {
		case bridge.WireAnthropic:
			targetWire = WireAnthropic
			rawTargetPath = "/v1/messages"
		case bridge.WireOpenAIChat:
			targetWire = WireOpenAIChat
			rawTargetPath = "/v1/chat/completions"
		case bridge.WireGenAI:
			targetWire = WireGenAI
			genMethod := "generateContent"
			if bridgeStream {
				genMethod = "streamGenerateContent"
				if parsedQuery == nil {
					parsedQuery = url.Values{}
				}
				parsedQuery.Set("alt", "sse")
				rawQuery = parsedQuery.Encode()
			}
			rawTargetPath = "/v1beta/models/" + backend.NativeModel + ":" + genMethod
		}
		facadePath, fErr := accessPointFacadePath(connection.Surface, targetWire, backend.NativeModel, rawTargetPath)
		if fErr != nil {
			return nil, &backendFailure{http.StatusServiceUnavailable, "SURFACE_UNSUPPORTED", "model surface cannot serve this protocol"}
		}
		ctx := withSurfaceRead(withAccessPointModelAlias(withAccessPointCall(r.Context(), call), in.name), read)
		plan := bridgeResponsePlan{name: in.bridge, model: in.name, stream: bridgeStream}
		ctx = context.WithValue(ctx, bridgeResponseKey{}, plan)
		inner := delegateRequestContext(r, ctx, "/api/v1/llm/gateway/"+backend.SurfaceRef+facadePath, backend.SurfaceRef, translated)
		inner.URL.RawQuery = rawQuery
		inner.Header.Set("Content-Type", "application/json")
		if bridgeStream {
			inner.Header.Set("Accept", "text/event-stream")
		}
		return inner, nil
	}
	serving := accessPointWireProtocols(connection.Surface.Protocol)
	reachable := false
	for _, p := range serving {
		if p == protocol {
			reachable = true
		}
	}
	if !reachable {
		served := accessPointServedWiresWithBridge(connection.Surface, backend.NativeModel, in.bridge)
		paths := make([]string, 0, len(served))
		for _, p := range served {
			paths = append(paths, p+" ("+accessPointWirePath(p)+")")
		}
		return nil, &backendFailure{http.StatusBadRequest, "PROTOCOL_MISMATCH", fmt.Sprintf("model %q is not served through %s; it is served through: %s", in.name, protocol, strings.Join(paths, ", "))}
	}
	path, body := in.local, data
	rawQuery := r.URL.RawQuery
	if in.azure {
		// api-version is accepted and ignored: the surface pins its own.
		rawQuery = dropAPIVersion(rawQuery)
	}
	if (in.deployment != "" || protocol == WireCloudCodePA) && !in.bodyHasModel {
		// A deployment-route or CloudCodePA code-assist body without a model
		// gets the native one, so every surface and quota bound sees the model.
		if body, err = insertBodyModel(data, backend.NativeModel); err != nil {
			return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", err.Error()}
		}
		data = body
	}
	if accessPointWebSocket(protocol) {
		body = nil
		rawQuery = url.Values{"model": {backend.NativeModel}}.Encode()
	}
	if in.name != backend.NativeModel {
		switch {
		case protocol == WireGenAI && in.method != "":
			path = "/v1beta/models/" + backend.NativeModel + ":" + in.method
			if m, mErr := bodyModel(body); mErr == nil && strings.TrimPrefix(m, "models/") == in.name {
				if rewritten, rErr := rewriteBodyModel(body, backend.NativeModel); rErr == nil {
					body = rewritten
				}
			}
			if connection.Surface.IsBusinessAICode() {
				if exp, expErr := bodyBusinessAICodeExperience(body); expErr == nil && exp == in.name {
					if rewritten, rErr := rewriteBusinessAICodeExperience(body, backend.NativeModel); rErr == nil {
						body = rewritten
					}
				}
			}
		case protocol == WireBusinessAICode:
			if body, err = rewriteBusinessAICodeExperience(body, backend.NativeModel); err != nil {
				return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", err.Error()}
			}
		case protocol == WireBedrockConverse || protocol == WireBedrockInvoke:
			// The path selects the model; the body is relayed untouched.
			path = "/model/" + backend.NativeModel + "/" + in.method
		case protocol == WireOpenAIRealtime:
			// rawQuery already carries the native model.
		case accessPointBodyModelWire(protocol, r.Header.Get("Content-Type")) && accessPointAliasRewritable(connection.Surface):
			// Only the request's model value changes; the response keeps
			// the provider's native model name.
			if protocol == WireCloudCodePA && !in.bodyHasModel {
				// insertBodyModel above already wrote backend.NativeModel.
			} else {
				if in.top.documentOf(data) == nil {
					if in.top, err = parseRequestBody(data); err != nil {
						return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", err.Error()}
					}
				}
				if in.top, err = in.top.withModel(backend.NativeModel); err != nil {
					return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", err.Error()}
				}
				body = in.top.data
			}
		case accessPointMultipartModelWire(protocol, r.Header.Get("Content-Type")) && accessPointAliasRewritable(connection.Surface):
			// The upload is copied through unchanged except for the one
			// "model" form field; Content-Length follows the new body.
			if body, err = rewriteMultipartAlias(data, r.Header.Get("Content-Type"), in.name, backend.NativeModel); err != nil {
				return nil, &backendFailure{http.StatusBadRequest, "INVALID_REQUEST", err.Error()}
			}
		default:
			return nil, &backendFailure{http.StatusServiceUnavailable, "MODEL_ALIAS_UNSUPPORTED", "this wire relays the body verbatim; the model name must be the native name"}
		}
	}
	if attempt := routeAttemptFrom(r.Context()); attempt != nil && connection.Surface.IsBusinessAICode() && connection.Surface.BusinessAICode != nil && connection.Surface.BusinessAICode.UserTier != "" && (protocol == WireBusinessAICode || protocol == WireGenAI) {
		if callerTier, tErr := bodyBusinessAICodeUserTier(body); tErr == nil && callerTier != connection.Surface.BusinessAICode.UserTier {
			approved := false
			for _, candBackend := range attempt.route.backends {
				if candConn, cErr := h.accessPointSurface(r.Context(), tenant, candBackend.SurfaceRef); cErr == nil && businessAICodeSurfaceAllowsTier(candConn.Surface, callerTier) {
					approved = true
					break
				}
			}
			if approved {
				if rewritten, rErr := rewriteBusinessAICodeUserTier(body, connection.Surface.BusinessAICode.UserTier); rErr == nil {
					body = rewritten
				}
			}
		}
	}
	if path, err = accessPointFacadePath(connection.Surface, protocol, backend.NativeModel, path); err != nil {
		return nil, &backendFailure{http.StatusServiceUnavailable, "SURFACE_UNSUPPORTED", "model surface cannot serve this protocol"}
	}
	ctx := withSurfaceRead(withAccessPointModelAlias(withAccessPointCall(r.Context(), call), in.name), read)
	inner := delegateRequestContext(r, ctx, "/api/v1/llm/gateway/"+backend.SurfaceRef+path, backend.SurfaceRef, body)
	if doc := in.top.documentOf(body); doc != nil {
		inner.Body = &parsedBody{replacedBody: replacedBody{readCloser(body), r.Body}, doc: doc}
	}
	inner.URL.RawQuery = rawQuery
	return inner, nil
}

func filterAliasServedWires(alias string, wires []string) []string {
	if !strings.ContainsAny(alias, "/:") {
		return wires
	}
	out := make([]string, 0, len(wires))
	for _, w := range wires {
		if w == WireGenAI {
			continue
		}
		out = append(out, w)
	}
	return out
}

type accessPointListedModel struct {
	Entry        AccessPointModel
	ModelID      string
	Publisher    string
	Protocols    []string
	Granted      []string // the protocols on which the caller may call it
	GenAIMethods []string
	Capabilities *modelapi.ModelCapabilities
}

func genAISupportedMethods(s modelapi.Surface) []string {
	if s.IsBusinessAICode() {
		methods := []string{}
		for _, op := range s.Operations {
			switch op.ID {
			case modelapi.BusinessAICodeGenerateOperation:
				methods = append(methods, "generateContent")
			case modelapi.BusinessAICodeStreamGenerateOperation:
				methods = append(methods, "streamGenerateContent")
			}
		}
		return methods
	}
	if s.IsCloudCodePA() {
		methods := []string{}
		for _, op := range s.Operations {
			switch op.ID {
			case modelapi.CloudCodePAGenerateOperation:
				methods = append(methods, "generateContent")
			case modelapi.CloudCodePAStreamGenerateOperation:
				methods = append(methods, "streamGenerateContent")
			case modelapi.CloudCodePACountTokensOperation:
				methods = append(methods, "countTokens")
			}
		}
		return methods
	}
	return []string{"generateContent", "streamGenerateContent", "countTokens", "embedContent"}
}

func genAISupportedMethodsForEntry(s modelapi.Surface, bridgeName string) []string {
	if bridgeName == bridge.GenAIToAnthropic {
		return []string{"generateContent", "streamGenerateContent"}
	}
	return genAISupportedMethods(s)
}

// listedModels returns the access point's models the caller may use now.
func (h *ConnectedHandler) listedModels(r *http.Request, tenant string, ap AccessPoint) []accessPointListedModel {
	out := []accessPointListedModel{}
	compiled, pErr := h.compiledAccessPolicies(r.Context(), tenant)
	if pErr != nil {
		// Fail closed: never disclose models if access policy state cannot be loaded.
		return out
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		return out
	}
	scopes, err := h.effectiveScopes(r.Context(), GetWIFIdentity(r.Context()), access.Scopes)
	if err != nil {
		return out
	}
	var apCaller accesspolicy.Caller
	var apFacts accesspolicy.AccessPoint
	now := time.Now().UTC()
	if len(compiled) > 0 {
		apCaller = h.accessPolicyCaller(r)
		apFacts = accesspolicy.AccessPoint{ID: ap.ID, Labels: ap.Labels}
	}
	for _, entry := range ap.Models {
		var listed *accessPointListedModel
		// A routed model is listed when the caller may use any backend; it
		// is described by the first such backend (backends serve the same
		// wires, which is checked when the access point is saved). A call
		// goes to another backend when the first is not granted, so the
		// grants of each count.
		for _, backend := range entry.allBackends() {
			connection, err := h.accessPointSurface(r.Context(), tenant, backend.SurfaceRef)
			if err != nil {
				continue
			}
			modelID, err := connection.Surface.ModelID(backend.NativeModel)
			if err != nil || !scopeAllowed(scopes, "llm:model:"+modelID) {
				continue
			}
			if len(compiled) > 0 {
				visible := accesspolicy.VisibleCompiled(r.Context(), compiled, accesspolicy.EvalInput{
					Plane:       accesspolicy.PlaneModel,
					Now:         now,
					Caller:      apCaller,
					AccessPoint: apFacts,
					Request: accesspolicy.RequestFacts{
						TenantID: tenant,
						Method:   r.Method,
						Path:     r.URL.Path,
						Protocol: connection.Surface.Protocol,
						Alias:    entry.Name,
						TraceID:  GetRequestID(r.Context()),
					},
					Model: accesspolicy.ModelFacts{
						ID:          modelID,
						Alias:       entry.Name,
						NativeModel: backend.NativeModel,
						Provider:    connection.Surface.EffectiveProvider(),
						Protocol:    connection.Surface.Protocol,
						SurfaceID:   backend.SurfaceRef,
						Labels:      connection.Surface.LabelsForModel(backend.NativeModel),
					},
					Surface: accesspolicy.SurfaceFacts{
						ID:        backend.SurfaceRef,
						Provider:  connection.Surface.EffectiveProvider(),
						Protocol:  connection.Surface.Protocol,
						Origin:    connection.Surface.Origin,
						Location:  connection.Surface.Location,
						Publisher: connection.Surface.Publisher,
					},
				})
				if !visible {
					continue
				}
			}
			effBridge := effectiveBackendBridge(entry, backend)
			if listed != nil {
				listed.addGranted(grantedWires(scopes, connection.Surface, backend, effBridge, listed.Protocols))
				continue
			}
			wires := h.modelWires(r.Context(), tenant, entry, backend, connection.Surface)
			genMethods := genAISupportedMethodsForEntry(connection.Surface, effBridge)
			if slices.Contains(wires, WireGenAI) && len(genMethods) == 0 {
				genMethods = []string{"generateContent", "streamGenerateContent"}
			}
			caps := modelapi.MergeModelCapabilities(connection.Surface.CapabilitiesForModel(backend.NativeModel), entry.Capabilities)
			listed = &accessPointListedModel{Entry: entry, ModelID: modelID, Publisher: connection.Surface.Publisher, Protocols: wires, Granted: []string{}, GenAIMethods: genMethods, Capabilities: caps}
			listed.addGranted(grantedWires(scopes, connection.Surface, backend, effBridge, listed.Protocols))
		}
		if listed != nil {
			out = append(out, *listed)
		}
	}
	return out
}

func (m *accessPointListedModel) addGranted(wires []string) {
	for _, wire := range wires {
		if !slices.Contains(m.Granted, wire) {
			m.Granted = append(m.Granted, wire)
		}
	}
}

// grantedWires returns those of the wires on which the caller has the grant of
// the surface operation that a call becomes. That is the streamed operation if
// there is one, because that is what coding clients use. The grant of the
// model is checked before.
func grantedWires(scopes []string, s modelapi.Surface, backend routing.Backend, bridgeName string, wires []string) []string {
	var granted []string
	for _, wire := range wires {
		target := wire
		if matchModelBridge(bridgeName, wire, s.Protocol) {
			spec, _ := bridge.LookupSpec(bridgeName)
			target = spec.TargetWire
		}
		for _, stream := range []bool{true, false} {
			call, err := accessPointWireCall(s, target, backend.NativeModel, stream)
			if err != nil {
				continue
			}
			op, _, ok := s.OperationFor(call.method, call.path)
			if !ok {
				continue
			}
			if scopeAllowed(scopes, "llm:surface:"+backend.SurfaceRef+":"+op.ID) {
				granted = append(granted, wire)
			}
			break
		}
	}
	return granted
}

func modelCapabilitiesPayload(c *modelapi.ModelCapabilities) map[string]any {
	if c == nil {
		return nil
	}
	out := map[string]any{}
	if c.InputTokenLimit != nil {
		out["input_token_limit"] = *c.InputTokenLimit
	}
	if c.OutputTokenLimit != nil {
		out["output_token_limit"] = *c.OutputTokenLimit
	}
	if c.ThinkingSupported != nil {
		out["thinking_supported"] = *c.ThinkingSupported
	}
	if c.DefaultTier != "" {
		out["default_tier"] = c.DefaultTier
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func genAIModelItem(m accessPointListedModel) map[string]any {
	item := map[string]any{
		"name":                       "models/" + m.Entry.Name,
		"displayName":                m.Entry.Name,
		"supportedGenerationMethods": m.GenAIMethods,
	}
	if c := m.Capabilities; c != nil {
		if c.InputTokenLimit != nil {
			item["inputTokenLimit"] = *c.InputTokenLimit
		}
		if c.OutputTokenLimit != nil {
			item["outputTokenLimit"] = *c.OutputTokenLimit
		}
		if c.ThinkingSupported != nil {
			item["thinking"] = *c.ThinkingSupported
		}
		if c.DefaultTier != "" {
			item["defaultTier"] = c.DefaultTier
		}
	}
	return item
}

// AccessPointListModels serves GET /ap/{id}/v1/models in the OpenAI shape,
// or the Anthropic shape when the request carries anthropic-version.
func (h *ConnectedHandler) AccessPointListModels(w http.ResponseWriter, r *http.Request) {
	protocol := WireOpenAIChat
	if r.Header.Get("anthropic-version") != "" {
		protocol = WireAnthropic
	}
	tenant, ap, call, ok := h.accessPointGate(w, r, modelErrorWriter(protocol))
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("llmplex") {
		refuseNative(w, protocol, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	listed := h.listedModels(r, tenant, ap)
	data := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		if protocol == WireAnthropic {
			item := map[string]any{"type": "model", "id": m.Entry.Name, "display_name": m.Entry.Name, "created_at": "1970-01-01T00:00:00Z", "protocols": m.Protocols, "granted_protocols": m.Granted}
			if caps := modelCapabilitiesPayload(m.Capabilities); caps != nil {
				item["capabilities"] = caps
			}
			data = append(data, item)
			continue
		}
		owner := m.Publisher
		if owner == "" {
			owner = "aiplex"
		}
		item := map[string]any{"id": m.Entry.Name, "object": "model", "created": 0, "owned_by": owner, "protocols": m.Protocols, "granted_protocols": m.Granted}
		if caps := modelCapabilitiesPayload(m.Capabilities); caps != nil {
			item["capabilities"] = caps
		}
		data = append(data, item)
	}
	w.Header().Set("Cache-Control", "no-store")
	if protocol == WireAnthropic {
		page := map[string]any{"data": data, "has_more": false, "first_id": nil, "last_id": nil}
		if len(data) > 0 {
			page["first_id"], page["last_id"] = data[0]["id"], data[len(data)-1]["id"]
		}
		JSON(w, http.StatusOK, page)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// AccessPointListGenAIModels serves GET /ap/{id}/v1beta/models in the Google
// GenAI shape, listing only models reachable through that protocol.
func (h *ConnectedHandler) AccessPointListGenAIModels(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, ok := h.accessPointGate(w, r, modelErrorWriter(WireGenAI))
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("llmplex") {
		refuseNative(w, WireGenAI, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	models := []map[string]any{}
	for _, m := range h.listedModels(r, tenant, ap) {
		for _, p := range m.Protocols {
			if p == WireGenAI {
				models = append(models, genAIModelItem(m))
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"models": models})
}

// missingGrantMessage explains a 403 from an admitted caller who lacks model
// grants. Admission lets a caller reach the access point; the model, surface
// and agent grants are separate and are set by an operator. The missing grants
// are named exactly; the suggested command grants the whole surface
// (llm:surface:{surface}:*) rather than the one operation. `user-scopes set`
// replaces the whole list, so the message tells the operator to keep the
// caller's existing scopes.
func missingGrantMessage(principal string, missing []string) string {
	if principal == "" {
		principal = "<principal-id>"
	}
	var suggest []string
	seen := map[string]bool{}
	for _, scope := range missing {
		if rest, ok := strings.CutPrefix(scope, "llm:surface:"); ok {
			if surface, _, found := strings.Cut(rest, ":"); found {
				scope = "llm:surface:" + surface + ":*"
			}
		}
		if !seen[scope] {
			seen[scope] = true
			suggest = append(suggest, scope)
		}
	}
	return fmt.Sprintf("this access point admits you, but your account is missing the grant(s): %s. An operator can add them with: aiplex agents user-scopes set %s --scopes %s (set replaces the list: include the scopes shown by `aiplex agents user-scopes get %s`)", strings.Join(missing, ", "), principal, strings.Join(suggest, ","), principal)
}

// maxRecordedModelName bounds the requested model name stored on a record.
const maxRecordedModelName = 128

// unknownModel answers 404 MODEL_NOT_FOUND and writes a ledger record for the
// admitted caller: status error, error_class model_not_found, no usage, no
// cost, and the requested name (sanitized, at most 128 characters) as
// model_id.
func unknownModel(h *ConnectedHandler, w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, name string, fail accessPointErrorWriter) {
	w, r, capture := h.beginUsage(w, r, tenant, usageledger.PlaneLLM, "")
	defer capture.finish()
	capture.set(func(rec *usageledger.Record) {
		rec.Operation = "unknown-model"
		rec.ModelID = boundedModelName(name)
		if call != nil {
			rec.AccessPointID, rec.CallerKind = call.ID, call.CallerKind
		}
	})
	capture.uncosted()
	capture.noteClass("model_not_found")
	fail(w, r, http.StatusNotFound, "MODEL_NOT_FOUND", fmt.Sprintf("model %q is not available through this access point", name))
}

// boundedModelName makes a caller-supplied model name safe to store: control
// characters and invalid UTF-8 are dropped and the result is cut to
// maxRecordedModelName characters.
func boundedModelName(name string) string {
	var b strings.Builder
	count := 0
	for _, c := range strings.ToValidUTF8(name, "") {
		if c < 0x20 || c == 0x7f || c == 0xfffd {
			continue
		}
		if count == maxRecordedModelName {
			break
		}
		b.WriteRune(c)
		count++
	}
	return strings.TrimSpace(b.String())
}
