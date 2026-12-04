package hooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	modelarmor "cloud.google.com/go/modelarmor/apiv1"
	"cloud.google.com/go/modelarmor/apiv1/modelarmorpb"
	"github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
)

// MaxModelArmorTextBytes caps inspection at 500,000 bytes for SDP's 0.5 MB limit.
// It bounds the complete combined text, not each part or a truncated prefix.
const MaxModelArmorTextBytes = 500_000

const maxModelArmorParts = 4096

// ModelArmorConfig is an operator-selected inspection template and dedicated
// Google identity. The regional endpoint is derived from Template; callers
// cannot choose another destination or supply scanner credentials.
//
// This adapter is block-only. Whole-context deidentification cannot safely be
// mapped back to multiple native JSON fields, so action must explicitly be deny.
type ModelArmorConfig struct {
	Template    string `json:"template"`
	IdentityRef string `json:"identity_ref"`
	Action      string `json:"action"`
}

var modelArmorTemplate = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]{0,19})/locations/([a-z][a-z0-9-]{0,62})/templates/([A-Za-z0-9][A-Za-z0-9_-]{0,62})$`)
var modelArmorIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Origin returns the sole credential destination for this template. Template
// resource names are validated before constructing a URL, including rejection
// of global, escapes, dot segments, extra paths, queries, and fragments.
func (c ModelArmorConfig) Origin() (string, error) {
	matches := modelArmorTemplate.FindStringSubmatch(c.Template)
	if len(matches) != 4 || matches[2] == "global" || strings.HasSuffix(matches[2], "-") {
		return "", errors.New("model_armor.template must be projects/PROJECT/locations/REGION/templates/TEMPLATE with a regional or multi-regional location")
	}
	return "https://modelarmor." + matches[2] + ".rep.googleapis.com", nil
}

func (c ModelArmorConfig) validate() error {
	if _, err := c.Origin(); err != nil {
		return err
	}
	if !modelArmorIdentity.MatchString(c.IdentityRef) {
		return errors.New("model_armor.identity_ref must name a dedicated Google scanner identity")
	}
	if c.Action != ActionDeny {
		return errors.New("model_armor.action must explicitly be deny; deidentification is not supported")
	}
	return nil
}

func modelArmorText(in Input) (string, error) {
	if len(in.Uninspected) != 0 || (len(in.Parts) == 0 && in.content == nil) || len(in.Parts) > maxModelArmorParts {
		return "", errors.New("Model Armor requires bounded inspectable text")
	}
	total := 0
	for _, part := range in.Parts {
		if !utf8.ValidString(part.Text) || len(part.Text) > MaxModelArmorTextBytes-total {
			return "", errors.New("Model Armor text is invalid or exceeds the inspection bound")
		}
		total += len(part.Text)
	}
	var text strings.Builder
	text.Grow(total)
	// No separator is inserted: a secret split over adjacent parts must remain
	// detectable. This can conservatively match across unrelated fields; this
	// representation is for blocking SDP inspection, not native prompt rewrite.
	for _, part := range in.Parts {
		text.WriteString(part.Text)
	}
	if in.content != nil && in.content.Format != "text" {
		if err := modelArmorStructuredText(&text, in); err != nil {
			return "", err
		}
	}
	if text.Len() == 0 {
		return "", errors.New("Model Armor has no text to inspect")
	}
	return text.String(), nil
}

func runModelArmor(ctx context.Context, rt Runtime, h Hook, in Input) (Verdict, error) {
	if h.ModelArmor == nil || h.ModelArmor.validate() != nil || rt.Client == nil || rt.GoogleToken == nil {
		return Verdict{}, errors.New("Model Armor configuration or credentials unavailable")
	}
	text, err := modelArmorText(in)
	if err != nil {
		return Verdict{}, err
	}
	method := "sanitizeUserPrompt"
	switch in.Phase {
	case PhaseRequest:
	case PhaseResponse:
		if in.Plane != PlaneTools {
			method = "sanitizeModelResponse"
		}
	default:
		return Verdict{}, errors.New("Model Armor phase unsupported")
	}
	cfg := h.ModelArmor
	origin, _ := cfg.Origin()
	token, err := rt.GoogleToken(ctx, cfg.IdentityRef, origin)
	if err != nil || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return Verdict{}, errors.New("Model Armor credentials unavailable")
	}
	if ctx.Err() != nil {
		return Verdict{}, errors.New("Model Armor inspection cancelled")
	}
	client := *rt.Client
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = modelArmorTransport{base: base, origin: origin, path: "/v1/" + cfg.Template + ":" + method, template: cfg.Template, token: token}
	// The generated client may log request/response bodies at debug level.
	// Inspection content must never enter application logs at any log level.
	api, err := modelarmor.NewRESTClient(ctx, option.WithEndpoint(origin), option.WithHTTPClient(&client), option.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		return Verdict{}, errors.New("Model Armor client unavailable")
	}
	defer api.Close()
	data := &modelarmorpb.DataItem{DataItem: &modelarmorpb.DataItem_Text{Text: text}}
	// One combined request per phase. Retries would duplicate sensitive uploads
	// and cost without an idempotency contract; failures remain unknown.
	noRetry := gax.WithRetry(func() gax.Retryer { return nil })
	var result *modelarmorpb.SanitizationResult
	if method == "sanitizeUserPrompt" {
		response, callErr := api.SanitizeUserPrompt(ctx, &modelarmorpb.SanitizeUserPromptRequest{Name: cfg.Template, UserPromptData: data}, noRetry)
		if callErr != nil {
			return Verdict{}, errors.New("Model Armor inspection unavailable")
		}
		result = response.GetSanitizationResult()
	} else {
		response, callErr := api.SanitizeModelResponse(ctx, &modelarmorpb.SanitizeModelResponseRequest{Name: cfg.Template, ModelResponseData: data}, noRetry)
		if callErr != nil {
			return Verdict{}, errors.New("Model Armor inspection unavailable")
		}
		result = response.GetSanitizationResult()
	}
	return modelArmorDecision(result)
}

// modelArmorTransport bounds responses before the generated client reads them,
// rejects ambiguous JSON, and restricts credential transmission to the exact
// configured API method. No provider error body or credential is returned.
type modelArmorTransport struct {
	base                   http.RoundTripper
	origin, path, template string
	token                  string
}

func (t modelArmorTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["$alt"]) != 1 || query.Get("$alt") != "json;enum-encoding=int" ||
		r.Method != http.MethodPost || r.URL.Scheme+"://"+r.URL.Host != t.origin || r.URL.Path != t.path ||
		r.URL.RawPath != "" || r.URL.User != nil || r.URL.Fragment != "" || r.Context().Err() != nil {
		return nil, errors.New("Model Armor request destination refused")
	}
	req := r.Clone(r.Context())
	req.Host = ""
	req.Header = http.Header{
		"Authorization":         {"Bearer " + t.token},
		"Content-Type":          {"application/json"},
		"Accept":                {"application/json"},
		"X-Goog-Request-Params": {"name=" + url.QueryEscape(t.template)},
	}
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, errors.New("Model Armor transport unavailable")
	}
	if response == nil || response.Body == nil {
		return nil, errors.New("Model Armor response unavailable")
	}
	defer response.Body.Close()
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != http.StatusOK || err != nil || mediaType != "application/json" {
		return nil, errors.New("Model Armor response refused")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxSidecarResponse+1))
	if err != nil || len(data) > maxSidecarResponse {
		return nil, errors.New("Model Armor response exceeds the inspection bound")
	}
	if _, err := parseJSON(data); err != nil {
		return nil, errors.New("Model Armor response is not unambiguous JSON")
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	response.ContentLength = int64(len(data))
	return response, nil
}

type modelArmorFilter interface {
	GetExecutionState() modelarmorpb.FilterExecutionState
	GetMatchState() modelarmorpb.FilterMatchState
	GetMessageItems() []*modelarmorpb.MessageItem
}

func modelArmorDecision(result *modelarmorpb.SanitizationResult) (Verdict, error) {
	unknown := errors.New("Model Armor did not establish a complete inspection decision")
	if result == nil || result.GetInvocationResult() != modelarmorpb.InvocationResult_SUCCESS {
		return Verdict{}, unknown
	}
	if meta := result.GetSanitizationMetadata(); meta != nil && (meta.GetErrorCode() != 0 || meta.GetErrorMessage() != "") {
		return Verdict{}, unknown
	}
	filters := result.GetFilterResults()
	if filters["sdp"].GetSdpFilterResult().GetInspectResult() == nil {
		return Verdict{}, unknown
	}
	matched, sensitive := false, false
	for name, filter := range filters {
		var status modelArmorFilter
		switch name {
		case "sdp":
			inspection := filter.GetSdpFilterResult().GetInspectResult()
			if inspection == nil || inspection.GetFindingsTruncated() || (len(inspection.GetFindings()) != 0 && inspection.GetMatchState() != modelarmorpb.FilterMatchState_MATCH_FOUND) {
				return Verdict{}, unknown
			}
			status = inspection
			sensitive = inspection.GetMatchState() == modelarmorpb.FilterMatchState_MATCH_FOUND
		case "rai":
			status = filter.GetRaiFilterResult()
		case "pi_and_jailbreak":
			status = filter.GetPiAndJailbreakFilterResult()
		case "malicious_uris":
			status = filter.GetMaliciousUriFilterResult()
		case "csam":
			status = filter.GetCsamFilterFilterResult()
		case "virus_scan":
			status = filter.GetVirusScanFilterResult()
		default:
			return Verdict{}, unknown
		}
		if status.GetExecutionState() != modelarmorpb.FilterExecutionState_EXECUTION_SUCCESS {
			return Verdict{}, unknown
		}
		for _, message := range status.GetMessageItems() {
			if message == nil || message.GetMessageType() != modelarmorpb.MessageItem_INFO {
				return Verdict{}, unknown
			}
		}
		switch status.GetMatchState() {
		case modelarmorpb.FilterMatchState_NO_MATCH_FOUND:
		case modelarmorpb.FilterMatchState_MATCH_FOUND:
			matched = true
		default:
			return Verdict{}, unknown
		}
	}
	if (!matched && result.GetFilterMatchState() != modelarmorpb.FilterMatchState_NO_MATCH_FOUND) || (matched && result.GetFilterMatchState() != modelarmorpb.FilterMatchState_MATCH_FOUND) {
		return Verdict{}, unknown
	}
	if sensitive {
		return Verdict{Action: Deny, Rule: "sdp_match", Counts: map[string]int{"sdp_match": 1}}, nil
	}
	if matched {
		return Verdict{Action: Deny, Rule: "model_armor_match", Counts: map[string]int{"model_armor_match": 1}}, nil
	}
	// This records a successful configured detector result, never a universal
	// assertion that the original request or every modality is PII-free.
	return Verdict{Action: Allow, Counts: map[string]int{"sdp_no_match": 1}}, nil
}
