package otlpingest

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Harness names, as stored in the record's harness field.
const (
	HarnessClaudeCode  = "claude-code"
	HarnessCodex       = "codex"
	HarnessGeminiCLI   = "gemini-cli"
	HarnessAntigravity = "antigravity"
	// HarnessUnknown labels counters for events no harness claims.
	HarnessUnknown = "unknown"
)

// Sender is the verified caller. The caller of MapLogs fills it from the
// verified token only.
type Sender struct {
	TenantID         string
	PrincipalID      string
	PrincipalDisplay string
	ActorID          string
	ActorDisplay     string
	ClientID         string
	// CallerKind is agent, user or client, derived from the token.
	CallerKind string
}

// LogsResult is the outcome of mapping one logs export.
type LogsResult struct {
	// Records are the reported records, without cost estimates for events that
	// carried no cost. Their IDs are deterministic (see RecordID), so storing
	// a retried export again conflicts instead of duplicating.
	Records []usageledger.Record
	// Rejected counts records that were recognized but unusable, with up to a
	// few content-free reasons in Errors.
	Rejected int64
	Errors   []string
	// Unmapped counts log records not turned into a record: events with no
	// usage (prompts, tool results, ...) and events no harness claims. They are
	// counted by harness in UnmappedByHarness and are the candidates for
	// forwarding.
	Unmapped          int64
	UnmappedByHarness map[string]int64
	// Forward holds only the unmapped records, with their resource and scope
	// (nil when there are none).
	Forward *collogs.ExportLogsServiceRequest
}

// Limits of the retention window an event timestamp may fall in.
const (
	maxFuture = 10 * time.Minute
	maxErrors = 5
)

// MapLogs maps the log records of an export. now and retention bound event
// timestamps (a record from the future or older than the ledger keeps is
// rejected).
func MapLogs(req *collogs.ExportLogsServiceRequest, sender Sender, now time.Time, retention time.Duration) LogsResult {
	res := LogsResult{UnmappedByHarness: map[string]int64{}}
	if retention <= 0 {
		retention = usageledger.DefaultRetention
	}
	for _, rl := range req.GetResourceLogs() {
		resAttrs := rl.GetResource().GetAttributes()
		resDup := hasDuplicateKVs(resAttrs)
		resource := attrSet{resource: toMap(resAttrs)}
		var forwardScopes []*logspb.ScopeLogs
		for _, sl := range rl.GetScopeLogs() {
			scopeDup := hasDuplicateKVs(sl.GetScope().GetAttributes())
			var forwardRecords []*logspb.LogRecord
			for _, lr := range sl.GetLogRecords() {
				if lr == nil {
					res.Rejected++
					if len(res.Errors) < maxErrors {
						res.Errors = append(res.Errors, "empty log record")
					}
					continue
				}
				if resDup || scopeDup || hasDuplicateKVs(lr.GetAttributes()) || hasDuplicateAnyValue(lr.GetBody()) {
					res.Rejected++
					if len(res.Errors) < maxErrors {
						res.Errors = append(res.Errors, "duplicate attribute key")
					}
					continue
				}
				attrs := attrSet{resource: resource.resource, record: toMap(lr.GetAttributes()), body: lr.GetBody().GetKvlistValue()}
				harness, event := classify(lr, attrs)
				var (
					rec    *usageledger.Record
					reason string
				)
				if harness != "" {
					rec, reason = mapEvent(harness, event, lr, attrs, sender, now, retention)
				}
				switch {
				case rec != nil:
					res.Records = append(res.Records, *rec)
				case reason != "":
					res.Rejected++
					if len(res.Errors) < maxErrors {
						res.Errors = append(res.Errors, reason)
					}
				default:
					res.Unmapped++
					label := harness
					if label == "" {
						label = HarnessUnknown
					}
					res.UnmappedByHarness[label]++
					if !isBusinessAICodeLog(event, attrs) {
						forwardRecords = append(forwardRecords, lr)
					}
				}
			}
			if len(forwardRecords) > 0 {
				forwardScopes = append(forwardScopes, &logspb.ScopeLogs{Scope: sl.GetScope(), SchemaUrl: sl.GetSchemaUrl(), LogRecords: forwardRecords})
			}
		}
		if len(forwardScopes) > 0 {
			if res.Forward == nil {
				res.Forward = &collogs.ExportLogsServiceRequest{}
			}
			rlOut := &logspb.ResourceLogs{Resource: rl.GetResource(), SchemaUrl: rl.GetSchemaUrl(), ScopeLogs: forwardScopes}
			res.Forward.ResourceLogs = append(res.Forward.ResourceLogs, rlOut)
		}
	}
	return res
}

// ---- attribute access ----

const maxAttrDepth = 8

type attrSet struct {
	record, resource map[string]*commonpb.AnyValue
	body             *commonpb.KeyValueList
}

func hasDuplicateKVs(kvs []*commonpb.KeyValue) bool {
	if len(kvs) == 0 {
		return false
	}
	var stack []*commonpb.AnyValue
	if checkKVSlice(kvs, &stack) {
		return true
	}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if v == nil {
			continue
		}
		switch x := v.GetValue().(type) {
		case *commonpb.AnyValue_KvlistValue:
			if x.KvlistValue != nil && checkKVSlice(x.KvlistValue.GetValues(), &stack) {
				return true
			}
		case *commonpb.AnyValue_ArrayValue:
			if x.ArrayValue != nil {
				stack = append(stack, x.ArrayValue.GetValues()...)
			}
		}
	}
	return false
}

func checkKVSlice(kvs []*commonpb.KeyValue, stack *[]*commonpb.AnyValue) bool {
	if len(kvs) <= 1 {
		for _, kv := range kvs {
			if kv != nil && kv.Value != nil {
				*stack = append(*stack, kv.Value)
			}
		}
		return false
	}
	seen := make(map[string]struct{}, len(kvs))
	for _, kv := range kvs {
		if kv == nil {
			continue
		}
		if _, dup := seen[kv.Key]; dup {
			return true
		}
		seen[kv.Key] = struct{}{}
		if kv.Value != nil {
			*stack = append(*stack, kv.Value)
		}
	}
	return false
}

func hasDuplicateAnyValue(v *commonpb.AnyValue) bool {
	if v == nil {
		return false
	}
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_KvlistValue:
		if x.KvlistValue != nil {
			return hasDuplicateKVs(x.KvlistValue.GetValues())
		}
	case *commonpb.AnyValue_ArrayValue:
		return hasDuplicateKVs([]*commonpb.KeyValue{{Key: "_", Value: v}})
	}
	return false
}

func toMap(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	if len(kvs) == 0 {
		return nil
	}
	m := make(map[string]*commonpb.AnyValue, len(kvs))
	for _, kv := range kvs {
		if kv != nil && kv.Key != "" {
			m[kv.Key] = kv.Value
		}
	}
	return m
}

func lookupMap(m map[string]*commonpb.AnyValue, key string, depth int) *commonpb.AnyValue {
	if len(m) == 0 || key == "" || depth > maxAttrDepth {
		return nil
	}
	if v, ok := m[key]; ok && v != nil {
		return v
	}
	for i := 0; i < len(key); i++ {
		if key[i] != '.' {
			continue
		}
		prefix, rest := key[:i], key[i+1:]
		if prefix == "" || rest == "" {
			continue
		}
		if v, ok := m[prefix]; ok && v != nil {
			if kv := v.GetKvlistValue(); kv != nil {
				if found := lookupKVList(kv, rest, depth+1); found != nil {
					return found
				}
			}
		}
	}
	return nil
}

func lookupKVList(kv *commonpb.KeyValueList, key string, depth int) *commonpb.AnyValue {
	if kv == nil || key == "" || depth > maxAttrDepth {
		return nil
	}
	vals := kv.GetValues()
	for _, entry := range vals {
		if entry != nil && entry.Key == key && entry.Value != nil {
			return entry.Value
		}
	}
	for i := 0; i < len(key); i++ {
		if key[i] != '.' {
			continue
		}
		prefix, rest := key[:i], key[i+1:]
		if prefix == "" || rest == "" {
			continue
		}
		for _, entry := range vals {
			if entry != nil && entry.Key == prefix && entry.Value != nil {
				if nested := entry.Value.GetKvlistValue(); nested != nil {
					if found := lookupKVList(nested, rest, depth+1); found != nil {
						return found
					}
				}
			}
		}
	}
	return nil
}

func lookupAllMap(m map[string]*commonpb.AnyValue, key string, depth int) []*commonpb.AnyValue {
	if len(m) == 0 || key == "" || depth > maxAttrDepth {
		return nil
	}
	var out []*commonpb.AnyValue
	if v, ok := m[key]; ok && v != nil {
		out = append(out, v)
	}
	for i := 0; i < len(key); i++ {
		if key[i] != '.' {
			continue
		}
		prefix, rest := key[:i], key[i+1:]
		if prefix == "" || rest == "" {
			continue
		}
		if v, ok := m[prefix]; ok && v != nil {
			if kv := v.GetKvlistValue(); kv != nil {
				out = append(out, lookupAllKVList(kv, rest, depth+1)...)
			}
		}
	}
	return out
}

func lookupAllKVList(kv *commonpb.KeyValueList, key string, depth int) []*commonpb.AnyValue {
	if kv == nil || key == "" || depth > maxAttrDepth {
		return nil
	}
	var out []*commonpb.AnyValue
	vals := kv.GetValues()
	for _, entry := range vals {
		if entry != nil && entry.Key == key && entry.Value != nil {
			out = append(out, entry.Value)
		}
	}
	for i := 0; i < len(key); i++ {
		if key[i] != '.' {
			continue
		}
		prefix, rest := key[:i], key[i+1:]
		if prefix == "" || rest == "" {
			continue
		}
		for _, entry := range vals {
			if entry != nil && entry.Key == prefix && entry.Value != nil {
				if nested := entry.Value.GetKvlistValue(); nested != nil {
					out = append(out, lookupAllKVList(nested, rest, depth+1)...)
				}
			}
		}
	}
	return out
}

func isEmptyValue(v *commonpb.AnyValue) bool {
	return v == nil || v.GetValue() == nil
}

func (a attrSet) recordStr(keys ...string) string {
	for _, k := range keys {
		if v := lookupMap(a.record, k, 0); v != nil {
			if s, ok := stringOf(v); ok && s != "" {
				return s
			}
		}
		if v := lookupKVList(a.body, k, 0); v != nil {
			if s, ok := stringOf(v); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func (a attrSet) resourceStr(keys ...string) string {
	for _, k := range keys {
		if v := lookupMap(a.resource, k, 0); v != nil {
			if s, ok := stringOf(v); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func (a attrSet) str(keys ...string) string {
	if s := a.recordStr(keys...); s != "" {
		return s
	}
	return a.resourceStr(keys...)
}

func (a attrSet) integer(keys ...string) (int64, bool) {
	for _, k := range keys {
		if v := lookupMap(a.record, k, 0); v != nil {
			if n, ok := intOf(v); ok {
				return n, true
			}
		}
		if v := lookupKVList(a.body, k, 0); v != nil {
			if n, ok := intOf(v); ok {
				return n, true
			}
		}
	}
	for _, k := range keys {
		if v := lookupMap(a.resource, k, 0); v != nil {
			if n, ok := intOf(v); ok {
				return n, true
			}
		}
	}
	return 0, false
}

// tokenCounter extracts a nonnegative bounded token counter from the candidate
// keys. An absent or empty/null AnyValue returns (nil, true) so unknown stays
// nil (never zero); any present malformed, negative, non-integral, wrong-type,
// overflowing or > MaxRecordTokens value returns (nil, false) so MapLogs fails
// closed and rejects the record.
func (a attrSet) tokenCounter(keys ...string) (*int64, bool) {
	var found *int64
	check := func(v *commonpb.AnyValue, sameKeyVal **int64) bool {
		if isEmptyValue(v) {
			return true
		}
		n, ok := parseTokenCount(v)
		if !ok {
			return false
		}
		if *sameKeyVal != nil && **sameKeyVal != n {
			return false
		}
		if *sameKeyVal == nil {
			*sameKeyVal = usageledger.Int64(n)
		}
		if found == nil {
			found = usageledger.Int64(n)
		}
		return true
	}
	for _, k := range keys {
		var keyVal *int64
		for _, v := range lookupAllMap(a.record, k, 0) {
			if !check(v, &keyVal) {
				return nil, false
			}
		}
		for _, v := range lookupAllKVList(a.body, k, 0) {
			if !check(v, &keyVal) {
				return nil, false
			}
		}
	}
	if found != nil {
		return found, true
	}
	for _, k := range keys {
		var keyVal *int64
		for _, v := range lookupAllMap(a.resource, k, 0) {
			if !check(v, &keyVal) {
				return nil, false
			}
		}
	}
	return found, true
}

func parseTokenCount(v *commonpb.AnyValue) (int64, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_IntValue:
		if x.IntValue < 0 || x.IntValue > usageledger.MaxRecordTokens {
			return 0, false
		}
		return x.IntValue, true
	case *commonpb.AnyValue_DoubleValue:
		f := x.DoubleValue
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || f < 0 || f > float64(usageledger.MaxRecordTokens) {
			return 0, false
		}
		return int64(f), true
	case *commonpb.AnyValue_StringValue:
		s := strings.TrimSpace(x.StringValue)
		if s == "" {
			return 0, false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 || n > usageledger.MaxRecordTokens {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func (a attrSet) float(keys ...string) (float64, bool) {
	for _, k := range keys {
		if v := lookupMap(a.record, k, 0); v != nil {
			if f, ok := floatOf(v); ok {
				return f, true
			}
		}
		if v := lookupKVList(a.body, k, 0); v != nil {
			if f, ok := floatOf(v); ok {
				return f, true
			}
		}
	}
	for _, k := range keys {
		if v := lookupMap(a.resource, k, 0); v != nil {
			if f, ok := floatOf(v); ok {
				return f, true
			}
		}
	}
	return 0, false
}

func stringOf(v *commonpb.AnyValue) (string, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue, true
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10), true
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'f', -1, 64), true
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue), true
	}
	return "", false
}

// intOf reads a whole number from an int, an integral double or a numeric
// string (Claude Code exports some numbers as strings).
func intOf(v *commonpb.AnyValue) (int64, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_IntValue:
		return x.IntValue, true
	case *commonpb.AnyValue_DoubleValue:
		if x.DoubleValue == math.Trunc(x.DoubleValue) && math.Abs(x.DoubleValue) < 1<<53 {
			return int64(x.DoubleValue), true
		}
	case *commonpb.AnyValue_StringValue:
		n, err := strconv.ParseInt(strings.TrimSpace(x.StringValue), 10, 64)
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func floatOf(v *commonpb.AnyValue) (float64, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue, !math.IsNaN(x.DoubleValue) && !math.IsInf(x.DoubleValue, 0)
	case *commonpb.AnyValue_IntValue:
		return float64(x.IntValue), true
	case *commonpb.AnyValue_StringValue:
		f, err := strconv.ParseFloat(strings.TrimSpace(x.StringValue), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// ---- classification ----

const (
	businessAICodeResponseType = "type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceResponseLog"
	businessAICodeRequestType  = "type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceRequestLog"
)

func classifyBusinessAICodeLogName(raw string) string {
	logName := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasSuffix(logName, "businessaicode.googleapis.com/inference_response"),
		strings.HasSuffix(logName, "businessaicode.googleapis.com%2finference_response"):
		return "businessaicode.inference_response"
	case strings.HasSuffix(logName, "businessaicode.googleapis.com/inference_request"),
		strings.HasSuffix(logName, "businessaicode.googleapis.com%2finference_request"):
		return "businessaicode.inference_request"
	}
	return ""
}

func classifyBusinessAICodeEventName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if m := classifyBusinessAICodeLogName(trimmed); m != "" {
		return m
	}
	for _, prefix := range []string{"antigravity.businessaicode.", "businessaicode."} {
		if strings.HasPrefix(trimmed, prefix) {
			suffix := strings.TrimPrefix(trimmed, prefix)
			switch suffix {
			case "inference_response", "InferenceResponseLog":
				return "businessaicode.inference_response"
			case "inference_request", "InferenceRequestLog":
				return "businessaicode.inference_request"
			}
			if m := classifyBusinessAICodeLogName(suffix); m != "" {
				return m
			}
		}
	}
	return ""
}

func classifyBusinessAICode(name string, hasConflictingEvent bool, attrs attrSet) string {
	if exact := classifyBusinessAICodeEventName(name); exact != "" {
		return exact
	}
	switch attrs.recordStr("@type", "jsonPayload.@type", "protoPayload.@type") {
	case businessAICodeResponseType:
		return "businessaicode.inference_response"
	case businessAICodeRequestType:
		return "businessaicode.inference_request"
	}
	if m := classifyBusinessAICodeLogName(attrs.recordStr("gcp.log_name", "log.name", "logName")); m != "" {
		return m
	}
	if !hasConflictingEvent {
		if m := classifyBusinessAICodeLogName(attrs.resourceStr("gcp.log_name", "log.name", "logName")); m != "" {
			return m
		}
	}
	trimmed := strings.TrimSpace(name)
	if strings.HasPrefix(trimmed, "antigravity.businessaicode.") {
		return "businessaicode." + strings.TrimPrefix(trimmed, "antigravity.businessaicode.")
	}
	if strings.HasPrefix(trimmed, "businessaicode.") {
		return "businessaicode." + strings.TrimPrefix(trimmed, "businessaicode.")
	}
	return ""
}

func isBusinessAICodeLog(event string, attrs attrSet) bool {
	if strings.HasPrefix(event, "businessaicode.") || event == "inference_request" || event == "inference_response" {
		return true
	}
	switch attrs.recordStr("@type", "jsonPayload.@type", "protoPayload.@type") {
	case businessAICodeResponseType, businessAICodeRequestType:
		return true
	}
	return classifyBusinessAICodeLogName(attrs.recordStr("gcp.log_name", "log.name", "logName")) != ""
}

// classify names the harness and the event (without the harness prefix).
func classify(lr *logspb.LogRecord, attrs attrSet) (harness, event string) {
	explicitName := strings.TrimSpace(lr.GetEventName())
	if explicitName == "" {
		explicitName = strings.TrimSpace(attrs.recordStr("event.name"))
	}
	name := explicitName
	if name == "" {
		if s, ok := lr.GetBody().GetValue().(*commonpb.AnyValue_StringValue); ok && len(s.StringValue) <= 128 && !strings.ContainsAny(s.StringValue, " \n") {
			name = s.StringValue
		}
	}
	if exact := classifyBusinessAICodeEventName(name); exact != "" {
		return HarnessAntigravity, exact
	}
	if !strings.HasPrefix(name, "businessaicode.") && !strings.HasPrefix(name, "antigravity.businessaicode.") {
		for _, h := range []struct{ prefix, harness string }{{"claude_code.", HarnessClaudeCode}, {"codex.", HarnessCodex}, {"gemini_cli.", HarnessGeminiCLI}, {"antigravity.", HarnessAntigravity}} {
			if strings.HasPrefix(name, h.prefix) {
				return h.harness, strings.TrimPrefix(name, h.prefix)
			}
		}
		if name != "" && attrs.str("service.name") == HarnessClaudeCode {
			return HarnessClaudeCode, name
		}
		if name != "" && attrs.str("service.name") == HarnessAntigravity {
			return HarnessAntigravity, name
		}
	}
	hasConflictingEvent := explicitName != "" &&
		!strings.HasPrefix(explicitName, "businessaicode.") &&
		!strings.HasPrefix(explicitName, "antigravity.businessaicode.")
	if bacEvent := classifyBusinessAICode(name, hasConflictingEvent, attrs); bacEvent != "" {
		return HarnessAntigravity, bacEvent
	}
	return "", name
}

// ---- event mapping ----

// event is what a harness event tells us, before it becomes a record.
type event struct {
	name      string
	model     string
	status    string
	errClass  string
	http      int
	usage     *usageledger.Usage
	cost      usageledger.Cost
	latencyMS *int64
	session   string
	sequence  string
	promptID  string
	requestID string
	clientReq string
	insertID  string
	traceID   string
	spanID    string
	extra     map[string]string
}

// mapEvent returns a record for a usage-bearing event, (nil,"") for an
// event that is recognized but carries no usage or is unknown (unmapped), and
// (nil,reason) for a usage-bearing event that cannot be used.
func mapEvent(harness, name string, lr *logspb.LogRecord, attrs attrSet, sender Sender, now time.Time, retention time.Duration) (*usageledger.Record, string) {
	var ev *event
	var reason string
	switch harness {
	case HarnessClaudeCode:
		ev, reason = claudeEvent(name, attrs)
	case HarnessCodex:
		ev, reason = codexEvent(name, attrs)
	case HarnessGeminiCLI:
		ev, reason = geminiEvent(name, attrs)
	case HarnessAntigravity:
		ev, reason = antigravityEvent(name, attrs)
	}
	if reason != "" {
		return nil, harness + " " + name + ": " + reason
	}
	if ev == nil {
		return nil, ""
	}
	at, ok := eventTime(lr, attrs)
	if !ok {
		return nil, harness + " " + name + ": no usable timestamp"
	}
	if at.After(now.Add(maxFuture)) || at.Before(now.Add(-retention)) {
		return nil, harness + " " + name + ": timestamp outside the ledger's window"
	}
	ev.model = strings.TrimSpace(ev.model)
	ev.insertID = strings.TrimSpace(attrs.recordStr("gcp.insert_id", "insertId", "insert_id", "log.record.uid"))
	if t := lr.GetTraceId(); len(t) > 0 && !allZero(t) {
		ev.traceID = hex.EncodeToString(t)
	}
	if s := lr.GetSpanId(); len(s) > 0 && !allZero(s) {
		ev.spanID = hex.EncodeToString(s)
	}
	rec := usageledger.Record{
		TenantID: sender.TenantID, PrincipalID: sender.PrincipalID, PrincipalDisplay: sender.PrincipalDisplay,
		ActorID: sender.ActorID, ActorDisplay: sender.ActorDisplay, ClientID: sender.ClientID, CallerKind: sender.CallerKind,
		Plane: usageledger.PlaneLLM, Operation: harness + "." + name, ModelID: ev.model,
		Source: usageledger.SourceReported, Requests: 1,
		Status: ev.status, ErrorClass: ev.errClass, HTTPStatus: ev.http,
		Usage: ev.usage, Cost: ev.cost,
		Harness: harness, HarnessVersion: boundedText(attrs.str("service.version", "app.version"), 64),
		SessionID: boundedText(ev.session, usageledger.MaxTextLength), ClientRequestID: validRequestID(ev.clientReq),
		FinishedAt: at.UTC(), StartedAt: at.UTC(),
	}
	if rec.Cost.Basis == "" {
		rec.Cost = usageledger.UnknownCost()
	}
	if ev.latencyMS != nil && *ev.latencyMS >= 0 && *ev.latencyMS <= int64(7*24*time.Hour/time.Millisecond) {
		rec.LatencyMS = *ev.latencyMS
		rec.StartedAt = at.UTC().Add(-time.Duration(*ev.latencyMS) * time.Millisecond)
	}
	rec.TraceID, rec.SpanID = recordIDs(lr)
	rec.ReportedAttributes = reportedAttributes(ev, attrs)
	rec.ID = RecordID(sender.TenantID, sender.PrincipalID, harness, ev, at)
	if err := rec.Validate(); err != nil {
		return nil, harness + " " + name + ": record is not valid"
	}
	return &rec, ""
}

// RecordID is the deterministic identifier of a reported event: the hash of
// (tenant, sender principal, harness, session, event timestamp, event name,
// sequence, prompt id, request ids, model, log insertId, traceId, spanId). The
// same event sent twice (an OTLP retry) therefore maps to the same record and
// the ledger rejects the second append.
func RecordID(tenant, principal, harness string, ev *event, at time.Time) string {
	h := sha256.New()
	for _, part := range []string{tenant, principal, harness, ev.session, strconv.FormatInt(at.UnixNano(), 10), ev.name, ev.sequence, ev.promptID, ev.requestID, ev.clientReq, ev.model, ev.insertID, ev.traceID, ev.spanID} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "ul_" + hex.EncodeToString(h.Sum(nil)[:16])
}

func eventTime(lr *logspb.LogRecord, attrs attrSet) (time.Time, bool) {
	switch {
	case lr.GetTimeUnixNano() > 0:
		return time.Unix(0, int64(lr.GetTimeUnixNano())), lr.GetTimeUnixNano() < math.MaxInt64
	case lr.GetObservedTimeUnixNano() > 0:
		return time.Unix(0, int64(lr.GetObservedTimeUnixNano())), lr.GetObservedTimeUnixNano() < math.MaxInt64
	}
	if s := attrs.str("event.timestamp"); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func recordIDs(lr *logspb.LogRecord) (trace, span string) {
	if t := lr.GetTraceId(); len(t) == 16 && !allZero(t) {
		trace = hex.EncodeToString(t)
		if s := lr.GetSpanId(); len(s) == 8 && !allZero(s) {
			span = hex.EncodeToString(s)
		}
	}
	return trace, span
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// reportedAttributes is the documented, bounded subset of sender labels kept
// on a record. Identity-like attributes (user.email, user.id, user.account_*,
// organization.id, prompts, tool inputs, error text, repository details) are
// never copied.
func reportedAttributes(ev *event, attrs attrSet) map[string]string {
	out := map[string]string{}
	put := func(key, value string) {
		if value = boundedText(value, usageledger.MaxLabelValueLength); value != "" && usageledger.ValidReportedAttributeKey(key) && len(out) < usageledger.MaxReportedAttributes {
			out[key] = value
		}
	}
	put("event", ev.name)
	put("prompt_id", ev.promptID)
	put("request_id", ev.requestID)
	for key, value := range ev.extra {
		put(key, value)
	}
	for _, m := range []struct{ from, to string }{{"app.entrypoint", "entrypoint"}, {"terminal.type", "terminal_type"}} {
		put(m.to, attrs.str(m.from))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// boundedText returns s when it is short printable UTF-8, else "".
func boundedText(s string, max int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return ""
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return ""
		}
	}
	return s
}

func validRequestID(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 0 || len(s) > 128 {
		return ""
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return ""
		}
	}
	return s
}

// ---- cost ----

// floatCost builds a reported-basis cost from a decimal USD amount, exactly
// from its shortest decimal representation (at most 12 places; more are
// rounded up so a cost is never understated by truncation).
func floatCost(usd float64, currency string) (usageledger.Cost, bool) {
	if usd < 0 || math.IsNaN(usd) || math.IsInf(usd, 0) || usd > 1e9 {
		return usageledger.UnknownCost(), false
	}
	text := strconv.FormatFloat(usd, 'f', -1, 64)
	whole, frac := text, ""
	if i := strings.IndexByte(text, '.'); i >= 0 {
		whole, frac = text[:i], text[i+1:]
	}
	roundUp := false
	if len(frac) > 12 {
		roundUp = strings.Trim(frac[12:], "0") != ""
		frac = frac[:12]
	}
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		digits = "0"
	}
	amount, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return usageledger.UnknownCost(), false
	}
	if roundUp {
		amount.Add(amount, big.NewInt(1))
	}
	return usageledger.Cost{Basis: usageledger.BasisReported, Currency: currency, Amount: amount.String(), Scale: uint8(len(frac))}, true
}

func microCost(micros int64, currency string) (usageledger.Cost, bool) {
	if micros < 0 {
		return usageledger.UnknownCost(), false
	}
	return usageledger.Cost{Basis: usageledger.BasisReported, Currency: currency, Amount: strconv.FormatInt(micros, 10), Scale: 6}, true
}

// ---- token arithmetic ----

func sumCounters(parts ...*int64) *int64 {
	var total int64
	for _, p := range parts {
		if p == nil || total > math.MaxInt64-*p {
			return nil
		}
		total += *p
	}
	return usageledger.Int64(total)
}
