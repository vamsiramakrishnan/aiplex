package modelapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

// Billing labels: the labels AIPlex itself sets on outgoing Vertex AI calls so
// that the Cloud Billing export can be grouped the way the usage ledger groups
// usage. Other components reconcile on these keys; do not rename them.
const (
	BillingLabelAccessPoint = "aiplex_access_point"
	BillingLabelSurface     = "aiplex_surface"
	BillingLabelTenant      = "aiplex_tenant"
	// BillingLabelPrefix is reserved: a caller's labels with this prefix are
	// removed before dispatch, so a caller cannot move cost to another team.
	BillingLabelPrefix = "aiplex_"
	// VertexLabelsHeader carries request labels for partner models on Vertex
	// AI (rawPredict and streamRawPredict): base64 of a JSON object.
	VertexLabelsHeader = "X-Vertex-AI-Labels"

	maxLabelLength          = 63
	maxGoogleRequestLabels  = 64
	maxPartnerRequestLabels = 32
)

// BillingLabelValue maps raw to a Google label value deterministically:
// lowercased, every character other than a-z, 0-9, '_' and '-' replaced by
// '_', and truncated to 63 bytes. ok is false when no letter or digit
// survives; the label is then omitted rather than guessed. Distinct inputs
// can share a value (case, '.', characters after the 63rd).
func BillingLabelValue(raw string) (string, bool) {
	var b strings.Builder
	meaningful := false
	for _, c := range strings.ToLower(raw) {
		if b.Len() == maxLabelLength {
			break
		}
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			meaningful = true
			b.WriteRune(c)
		case c == '_' || c == '-':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	if !meaningful {
		return "", false
	}
	return b.String(), true
}

// BillingAttribution is the verified attribution of one call. Every field
// comes from server state, never from the caller's request.
type BillingAttribution struct {
	TenantID      string
	AccessPointID string
	SurfaceID     string
}

// Labels returns the billing labels for a. A value that cannot be
// represented is left out. A tenant id that looks like an email address is
// left out too: labels must not carry personal data.
func (a BillingAttribution) Labels() map[string]string {
	out := map[string]string{}
	set := func(key, raw string) {
		if v, ok := BillingLabelValue(raw); ok {
			out[key] = v
		}
	}
	set(BillingLabelSurface, a.SurfaceID)
	set(BillingLabelAccessPoint, a.AccessPointID)
	if !strings.Contains(a.TenantID, "@") {
		set(BillingLabelTenant, a.TenantID)
	}
	return out
}

// billingLabelMode is how a surface operation carries billing labels.
type billingLabelMode int

const (
	billingLabelsNone billingLabelMode = iota
	billingLabelsBody
	billingLabelsHeader
)

// BillingLabelsEnabled reports whether s stamps billing labels: Google Cloud
// (Vertex AI) surfaces only, unless the surface sets billing_labels: false.
// Business AI Code, Cloud Code PA and provider surfaces (the Gemini Developer
// API among them) never do.
func (s Surface) BillingLabelsEnabled() bool {
	return s.vertexLabelSurface() && (s.BillingLabels == nil || *s.BillingLabels)
}

func (s Surface) vertexLabelSurface() bool {
	return s.Provider == nil && !s.IsBusinessAICode() && !s.IsCloudCodePA()
}

// billingLabelMode is where op carries labels on this surface. It does not
// depend on billing_labels: an opted-out surface still drops a caller's
// reserved aiplex_* labels, it only adds none of its own.
func (g *Gateway) billingLabelMode(op Operation) billingLabelMode {
	if !g.surface.vertexLabelSurface() {
		return billingLabelsNone
	}
	switch {
	case g.surface.Publisher == "google" && (op.ID == "models.generateContent" || op.ID == "models.streamGenerateContent"):
		return billingLabelsBody
	case g.surface.Publisher == "anthropic" && (op.ID == "models.rawPredict" || op.ID == "models.streamRawPredict"):
		return billingLabelsHeader
	}
	return billingLabelsNone
}

// billingLabels returns the labels AIPlex sets on this call: none when the
// surface opted out.
func (g *Gateway) billingLabels(ctx context.Context, trusted contracts.RequestContext) map[string]string {
	if !g.surface.BillingLabelsEnabled() {
		return nil
	}
	a := BillingAttribution{TenantID: trusted.TenantID, SurfaceID: g.surface.ID}
	if g.options.BillingAccessPoint != nil {
		a.AccessPointID = g.options.BillingAccessPoint(ctx)
	}
	return a.Labels()
}

// withBillingLabels returns body with the caller's reserved labels removed
// and labels set. It refuses a body whose labels field is not an object of
// strings, and one that would exceed Google's limit of 64 labels.
func withBillingLabels(body []byte, labels map[string]string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, badRequest("request body must be a JSON object")
	}
	merged := map[string]string{}
	reserved := false
	if raw, ok := doc["labels"]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		var caller map[string]string
		if err := json.Unmarshal(raw, &caller); err != nil {
			return nil, badRequest("labels must be an object of string values")
		}
		for k, v := range caller {
			if reservedBillingLabel(k) {
				reserved = true
				continue
			}
			merged[k] = v
		}
	}
	if len(labels) == 0 && !reserved {
		// Nothing to add or remove: dispatch the caller's bytes.
		return body, nil
	}
	for k, v := range labels {
		merged[k] = v
	}
	if len(merged) > maxGoogleRequestLabels {
		return nil, badRequest("labels: at most %d, including the %d that AIPlex sets", maxGoogleRequestLabels, len(labels))
	}
	if len(merged) == 0 {
		delete(doc, "labels")
	} else {
		encoded, err := marshalNoEscape(merged)
		if err != nil {
			return nil, badRequest("invalid labels")
		}
		doc["labels"] = encoded
	}
	return marshalNoEscape(doc)
}

func reservedBillingLabel(key string) bool {
	return strings.HasPrefix(strings.ToLower(key), BillingLabelPrefix)
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// vertexLabelsHeaderValue encodes labels for the X-Vertex-AI-Labels header.
func vertexLabelsHeaderValue(labels map[string]string) (string, error) {
	if len(labels) > maxPartnerRequestLabels {
		return "", fmt.Errorf("too many partner labels")
	}
	raw, err := marshalNoEscape(labels)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// applyBillingLabels stamps the billing labels on an outgoing Vertex AI
// request: in the body for Google models, in the X-Vertex-AI-Labels header
// for Anthropic models. It returns the body to dispatch.
func (g *Gateway) applyBillingLabels(mode billingLabelMode, labels map[string]string, body []byte, header http.Header) ([]byte, error) {
	switch mode {
	case billingLabelsBody:
		return withBillingLabels(body, labels)
	case billingLabelsHeader:
		header.Del(VertexLabelsHeader)
		if len(labels) == 0 {
			return body, nil
		}
		value, err := vertexLabelsHeaderValue(labels)
		if err != nil {
			return nil, badRequest("invalid billing labels")
		}
		header.Set(VertexLabelsHeader, value)
	}
	return body, nil
}
