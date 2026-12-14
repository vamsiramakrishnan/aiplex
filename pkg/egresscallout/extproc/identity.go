package extproc

import (
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/types/known/structpb"
)

// CallerIdentity holds server-verified caller identity extracted solely from
// Envoy dynamic metadata, plus optional correlation headers and stripped
// corporate assertion credentials.
type CallerIdentity struct {
	PrincipalID        string
	Groups             []string
	GroupsKnown        bool
	TenantID           string
	WorkloadKind       string
	IsServiceAccount   bool
	BearerToken        string
	IAPJWT             string
	RequestID          string
	Traceparent        string
	ProcessAssertion   string `json:"-"`
	ProcessQueryDigest string `json:"-"`
}

type denyError struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *denyError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

const (
	maxMetadataTraverseDepth = 8
	maxMetadataVisitedMaps   = 64
)

var metadataPriorityKeys = []string{"google_iap", "verified_jwt", "claims", "identity", "user", "caller", "principal"}

// ExtractVerifiedCaller extracts verified caller identity from Envoy filter
// dynamic metadata namespaces. HTTP identity headers are never trusted for
// principal, group, or tenant claims.
func ExtractVerifiedCaller(meta *corev3.Metadata, headers []*corev3.HeaderValue, cfg Config) (CallerIdentity, *denyError) {
	namespaces := cfg.MetadataNamespaces
	if namespaces == nil {
		namespaces = DefaultMetadataNamespaces()
	}

	var id CallerIdentity
	saDetected := false
	filterMeta := meta.GetFilterMetadata()
	for _, ns := range namespaces {
		st := filterMeta[ns]
		if st == nil {
			continue
		}
		for _, fields := range collectMetadataMaps(st) {
			if applyIdentityFieldsAndDetectSA(fields, &id, cfg.ProxyServiceAccount) {
				saDetected = true
			}
		}
	}

	if id.PrincipalID == "" {
		return CallerIdentity{}, &denyError{
			HTTPStatus: http.StatusUnauthorized,
			Code:       "UNAUTHENTICATED",
			Message:    "verified caller identity is required in Envoy metadata",
		}
	}

	if saDetected {
		id.IsServiceAccount = true
	}
	if !cfg.AllowNonHumanWorkloadMode && id.IsServiceAccount {
		return CallerIdentity{}, &denyError{
			HTTPStatus: http.StatusForbidden,
			Code:       "SHARED_PROXY_SA_FORBIDDEN",
			Message:    "service account identity is forbidden when non-human workload mode is disabled",
		}
	}

	extractHeaderCredentialsAndTracing(headers, cfg, &id)
	return id, nil
}

func collectMetadataMaps(st *structpb.Struct) []map[string]*structpb.Value {
	if st == nil || len(st.GetFields()) == 0 {
		return nil
	}
	var maps []map[string]*structpb.Value
	appendMetadataMaps(st.GetFields(), 0, &maps)
	return maps
}

func appendMetadataMaps(fields map[string]*structpb.Value, depth int, out *[]map[string]*structpb.Value) {
	if len(fields) == 0 || depth > maxMetadataTraverseDepth || len(*out) >= maxMetadataVisitedMaps {
		return
	}
	*out = append(*out, fields)
	seen := make(map[string]bool, len(metadataPriorityKeys))
	for _, key := range metadataPriorityKeys {
		seen[key] = true
		if sub := fields[key].GetStructValue(); sub != nil && len(sub.GetFields()) > 0 {
			appendMetadataMaps(sub.GetFields(), depth+1, out)
		}
	}
	otherKeys := make([]string, 0, len(fields))
	for key, val := range fields {
		if !seen[key] && val.GetStructValue() != nil && len(val.GetStructValue().GetFields()) > 0 {
			otherKeys = append(otherKeys, key)
		}
	}
	sort.Strings(otherKeys)
	for _, key := range otherKeys {
		if len(*out) >= maxMetadataVisitedMaps {
			return
		}
		appendMetadataMaps(fields[key].GetStructValue().GetFields(), depth+1, out)
	}
}

func applyIdentityFieldsAndDetectSA(fields map[string]*structpb.Value, id *CallerIdentity, proxySA string) bool {
	if id.PrincipalID == "" {
		id.PrincipalID = firstNonEmptyString(fields, "principal_id", "principal", "sub", "subject", "email")
	}
	if id.TenantID == "" {
		id.TenantID = firstNonEmptyString(fields, "tenant_id", "tenant")
	}
	if id.WorkloadKind == "" {
		id.WorkloadKind = firstNonEmptyString(fields, "workload_kind", "caller_kind")
	}
	if v, ok := fields["is_service_account"]; ok && v.GetBoolValue() {
		id.IsServiceAccount = true
	}
	applyGroupsFields(fields, id)
	if id.BearerToken == "" {
		id.BearerToken = firstNonEmptyString(fields, "bearer_token")
	}
	if id.IAPJWT == "" {
		id.IAPJWT = firstNonEmptyString(fields, "iap_jwt")
	}
	return mapHasServiceAccountSignal(fields, proxySA)
}

func applyGroupsFields(fields map[string]*structpb.Value, id *CallerIdentity) {
	if !id.GroupsKnown {
		if rawGroups, ok := fields["groups"]; ok && rawGroups != nil {
			if list := rawGroups.GetListValue(); list != nil {
				groups := make([]string, 0, len(list.GetValues()))
				for _, item := range list.GetValues() {
					if s := strings.TrimSpace(item.GetStringValue()); s != "" {
						groups = append(groups, s)
					}
				}
				id.Groups = groups
				id.GroupsKnown = true
			} else if rawStr := strings.TrimSpace(rawGroups.GetStringValue()); rawStr != "" {
				id.Groups = splitCSVNonEmpty(rawStr)
				id.GroupsKnown = true
			}
		}
	}
	if v, ok := fields["groups_known"]; ok && v.GetBoolValue() {
		id.GroupsKnown = true
	}
}

func firstNonEmptyString(fields map[string]*structpb.Value, keys ...string) string {
	for _, key := range keys {
		val, ok := fields[key]
		if !ok || val == nil {
			continue
		}
		if s := strings.TrimSpace(val.GetStringValue()); s != "" {
			return s
		}
	}
	return ""
}

func splitCSVNonEmpty(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func mapHasServiceAccountSignal(fields map[string]*structpb.Value, proxySA string) bool {
	if v, ok := fields["is_service_account"]; ok && v.GetBoolValue() {
		return true
	}
	wk := firstNonEmptyString(fields, "workload_kind", "caller_kind")
	if strings.EqualFold(wk, "service_account") {
		return true
	}
	trimmedProxySA := strings.TrimSpace(proxySA)
	for _, key := range []string{"principal_id", "principal", "sub", "subject", "email"} {
		c := firstNonEmptyString(fields, key)
		if c == "" {
			continue
		}
		lower := strings.ToLower(c)
		if strings.HasSuffix(lower, ".gserviceaccount.com") ||
			strings.HasPrefix(lower, "serviceaccount:") ||
			strings.HasPrefix(lower, "system:serviceaccount:") {
			return true
		}
		if trimmedProxySA != "" && strings.EqualFold(c, trimmedProxySA) {
			return true
		}
	}
	return false
}

func extractHeaderCredentialsAndTracing(headers []*corev3.HeaderValue, cfg Config, id *CallerIdentity) {
	idHeader := strings.ToLower(strings.TrimSpace(cfg.IdentityHeader))
	if idHeader != "" && validateIdentityHeader(idHeader) != nil {
		idHeader = ""
	}
	for _, hv := range headers {
		if hv == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(hv.GetKey()))
		if key == "" {
			continue
		}
		val := sanitizeHeaderValue(headerValueString(hv), 16384)
		if val == "" {
			continue
		}
		switch key {
		case "x-request-id":
			if id.RequestID == "" && len(val) <= 256 {
				id.RequestID = val
			}
		case "traceparent":
			if id.Traceparent == "" && len(val) <= 256 {
				id.Traceparent = val
			}
		default:
			if idHeader != "" && key == idHeader {
				assignIdentityHeaderToken(idHeader, val, id)
			}
		}
	}
}

func assignIdentityHeaderToken(headerName, val string, id *CallerIdentity) {
	if headerName == "x-goog-iap-jwt-assertion" {
		if id.IAPJWT == "" {
			id.IAPJWT = val
		}
		return
	}
	if len(val) > 7 && strings.EqualFold(val[:7], "bearer ") {
		token := strings.TrimSpace(val[7:])
		if token != "" && id.BearerToken == "" {
			id.BearerToken = token
		}
		return
	}
	if id.BearerToken == "" {
		id.BearerToken = val
	}
}

func headerValueString(hv *corev3.HeaderValue) string {
	if hv == nil {
		return ""
	}
	if len(hv.GetRawValue()) > 0 {
		return string(hv.GetRawValue())
	}
	return hv.GetValue()
}

func sanitizeHeaderValue(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLen || !utf8.ValidString(trimmed) {
		return ""
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ""
		}
	}
	return trimmed
}
