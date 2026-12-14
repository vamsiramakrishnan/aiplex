package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

var (
	baicVersionPattern          = regexp.MustCompile(`^v[0-9][A-Za-z0-9._-]{0,31}$`)
	baicAccessPointLocationPath = regexp.MustCompile(`^/v[0-9][A-Za-z0-9._-]{0,31}/projects/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/locations/([a-z0-9][a-z0-9-]{0,62}):(generateContent|streamGenerateContent|queryConfig|fetchQuotaStatus|fetchConfig|selfAssignLicense|sendTelemetry)$`)
)

type baicSurfaceCandidate struct {
	ref           string
	nativePath    string
	opID          string
	exposedModels []string
}

// bodyBusinessAICodeExperience strictly parses aicode.experience from a native
// Business AI Code request body.
func bodyBusinessAICodeExperience(data []byte) (string, error) {
	if err := modelapi.ValidateJSON(data); err != nil {
		return "", fmt.Errorf("request body must be one unambiguous JSON object")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil || doc == nil {
		return "", fmt.Errorf("request body must be one JSON object")
	}
	for key := range doc {
		if strings.EqualFold(key, "aicode") && key != "aicode" {
			return "", fmt.Errorf("ambiguous aicode field spelling")
		}
	}
	raw := doc["aicode"]
	if raw == nil {
		return "", fmt.Errorf("request body must include aicode.experience")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil || len(obj) != 1 || obj["experience"] == nil {
		return "", fmt.Errorf("aicode must be an object containing only experience")
	}
	var exp string
	if isJSONNull(obj["experience"]) || json.Unmarshal(obj["experience"], &exp) != nil || strings.TrimSpace(exp) == "" || exp != strings.TrimSpace(exp) {
		return "", fmt.Errorf("aicode.experience must be a non-empty string")
	}
	return exp, nil
}

// bodyBusinessAICodeUserTier parses entitlement.userTier when present.
func bodyBusinessAICodeUserTier(data []byte) (string, error) {
	if err := modelapi.ValidateJSON(data); err != nil {
		return "", fmt.Errorf("request body must be one unambiguous JSON object")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil || doc == nil {
		return "", fmt.Errorf("request body must be one JSON object")
	}
	for key := range doc {
		if strings.EqualFold(key, "entitlement") && key != "entitlement" {
			return "", fmt.Errorf("ambiguous entitlement field spelling")
		}
	}
	raw := doc["entitlement"]
	if raw == nil {
		return "", fmt.Errorf("request body omits entitlement.userTier")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil || len(obj) != 1 || obj["userTier"] == nil {
		return "", fmt.Errorf("entitlement must be an object containing only userTier")
	}
	var tier string
	if isJSONNull(obj["userTier"]) || json.Unmarshal(obj["userTier"], &tier) != nil || strings.TrimSpace(tier) == "" || tier != strings.TrimSpace(tier) {
		return "", fmt.Errorf("entitlement.userTier must be a non-empty string")
	}
	return tier, nil
}

func rewriteNestedSingleStringField(data []byte, outerField, innerField, newValue string) ([]byte, error) {
	if err := modelapi.ValidateJSON(data); err != nil {
		return nil, fmt.Errorf("request body must be one unambiguous JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, fmt.Errorf("request body must be one JSON object")
	}
	outerStart := -1
	var outerRaw json.RawMessage
	for dec.More() {
		keyToken, err := dec.Token()
		key, isString := keyToken.(string)
		if err != nil || !isString {
			return nil, fmt.Errorf("request body must be one JSON object")
		}
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("request body must be one JSON object")
		}
		if strings.EqualFold(key, outerField) && key != outerField {
			return nil, fmt.Errorf("ambiguous %s field spelling", outerField)
		}
		if key != outerField {
			continue
		}
		if outerStart >= 0 {
			return nil, fmt.Errorf("request body names %s twice", outerField)
		}
		outerEnd := int(dec.InputOffset())
		outerStart = outerEnd - len(value)
		if outerStart < 0 || !bytes.Equal(data[outerStart:outerEnd], value) {
			return nil, fmt.Errorf("invalid %s object", outerField)
		}
		outerRaw = value
	}
	if outerStart < 0 {
		return nil, fmt.Errorf("request body must include %s.%s", outerField, innerField)
	}
	innerDec := json.NewDecoder(bytes.NewReader(outerRaw))
	if open, err := innerDec.Token(); err != nil || open != json.Delim('{') {
		return nil, fmt.Errorf("%s must be an object containing only %s", outerField, innerField)
	}
	relStart, relEnd := -1, -1
	for innerDec.More() {
		keyToken, err := innerDec.Token()
		key, isString := keyToken.(string)
		if err != nil || !isString || key != innerField || relStart >= 0 {
			return nil, fmt.Errorf("%s must be an object containing only %s", outerField, innerField)
		}
		var strRaw json.RawMessage
		if err = innerDec.Decode(&strRaw); err != nil {
			return nil, fmt.Errorf("%s.%s must be a non-empty string", outerField, innerField)
		}
		relEnd = int(innerDec.InputOffset())
		relStart = relEnd - len(strRaw)
		if relStart < 0 || !bytes.Equal(outerRaw[relStart:relEnd], strRaw) || len(strRaw) < 2 || strRaw[0] != '"' {
			return nil, fmt.Errorf("%s.%s must be a non-empty string", outerField, innerField)
		}
		var existing string
		if json.Unmarshal(strRaw, &existing) != nil || strings.TrimSpace(existing) == "" || existing != strings.TrimSpace(existing) {
			return nil, fmt.Errorf("%s.%s must be a non-empty string", outerField, innerField)
		}
	}
	if closeTok, err := innerDec.Token(); err != nil || closeTok != json.Delim('}') || relStart < 0 {
		return nil, fmt.Errorf("%s must be an object containing only %s", outerField, innerField)
	}
	encoded, err := json.Marshal(newValue)
	if err != nil {
		return nil, err
	}
	start, end := outerStart+relStart, outerStart+relEnd
	out := make([]byte, 0, len(data)-(end-start)+len(encoded))
	out = append(out, data[:start]...)
	out = append(out, encoded...)
	return append(out, data[end:]...), nil
}

// rewriteBusinessAICodeExperience replaces aicode.experience in place and
// preserves every other byte of the JSON request body.
func rewriteBusinessAICodeExperience(data []byte, experience string) ([]byte, error) {
	return rewriteNestedSingleStringField(data, "aicode", "experience", experience)
}

// rewriteBusinessAICodeUserTier replaces entitlement.userTier in place and
// preserves every other byte of the JSON request body.
func rewriteBusinessAICodeUserTier(data []byte, tier string) ([]byte, error) {
	return rewriteNestedSingleStringField(data, "entitlement", "userTier", tier)
}

func businessAICodeSurfaceAllowsTier(s modelapi.Surface, tier string) bool {
	if s.BusinessAICode == nil || tier == "" {
		return false
	}
	if s.BusinessAICode.UserTier != "" {
		return s.BusinessAICode.UserTier == tier
	}
	for _, allowed := range s.BusinessAICode.AllowedUserTiers {
		if allowed == tier {
			return true
		}
	}
	return false
}

func (h *ConnectedHandler) findBusinessAICodeOperationSurfaces(ctx context.Context, tenant string, ap AccessPoint, httpMethod, reqLocation string, global bool, verb string) []baicSurfaceCandidate {
	exposedBySurface := map[string][]string{}
	seenModel := map[string]bool{}
	var surfaceOrder []string
	seenSurface := map[string]bool{}
	for _, entry := range ap.Models {
		for _, b := range entry.allBackends() {
			if !seenSurface[b.SurfaceRef] {
				seenSurface[b.SurfaceRef] = true
				surfaceOrder = append(surfaceOrder, b.SurfaceRef)
			}
			key := b.SurfaceRef + "\x00" + b.NativeModel
			if !seenModel[key] {
				seenModel[key] = true
				exposedBySurface[b.SurfaceRef] = append(exposedBySurface[b.SurfaceRef], b.NativeModel)
			}
		}
	}
	var candidates []baicSurfaceCandidate
	for _, ref := range surfaceOrder {
		conn, err := h.accessPointSurface(ctx, tenant, ref)
		if err != nil || !conn.Surface.IsBusinessAICode() {
			continue
		}
		if reqLocation != "" && conn.Surface.Location != reqLocation {
			continue
		}
		nativePath := "/" + conn.Surface.APIVersion + "/projects/" + conn.Surface.Project + "/locations/" + conn.Surface.Location + ":" + verb
		if global {
			nativePath = "/" + conn.Surface.APIVersion + ":" + verb
		}
		if op, _, installed := conn.Surface.OperationFor(httpMethod, nativePath); installed {
			var models []string
			for _, rawModel := range exposedBySurface[ref] {
				if modelID, mErr := conn.Surface.ModelID(rawModel); mErr == nil {
					models = append(models, modelID)
				}
			}
			if len(models) == 0 && len(conn.Surface.Models) > 0 {
				models = append(models, conn.Surface.Models...)
			}
			candidates = append(candidates, baicSurfaceCandidate{
				ref:           ref,
				nativePath:    nativePath,
				opID:          op.ID,
				exposedModels: models,
			})
		}
	}
	return candidates
}

func (h *ConnectedHandler) callerAuthorizedForBAICCandidate(r *http.Request, cand baicSurfaceCandidate) bool {
	if h.authorize(r, "llm:surface:"+cand.ref+":"+cand.opID) != nil {
		return false
	}
	if len(cand.exposedModels) == 0 {
		return true
	}
	for _, m := range cand.exposedModels {
		if h.authorize(r, "llm:model:"+m) == nil {
			return true
		}
	}
	return false
}

func (h *ConnectedHandler) serveBusinessAICodeControlCandidates(w http.ResponseWriter, r *http.Request, ap AccessPoint, call *accessPointCall, candidates []baicSurfaceCandidate, body []byte, fail accessPointErrorWriter) {
	if len(candidates) == 0 {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "no Business AI Code surface of this access point serves this operation")
		return
	}
	var authorized []baicSurfaceCandidate
	for _, cand := range candidates {
		if h.callerAuthorizedForBAICCandidate(r, cand) {
			authorized = append(authorized, cand)
		}
	}
	switch len(authorized) {
	case 0:
		fail(w, r, http.StatusForbidden, "FORBIDDEN", "operation denied on this access point")
		return
	case 1:
	default:
		fail(w, r, http.StatusConflict, "AMBIGUOUS_SURFACE", "more than one Business AI Code surface of this access point serves this operation")
		return
	}
	if ap.QoS != nil && h.Quota == nil {
		fail(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}
	chosen := authorized[0]
	inner := delegateRequest(r, call, "/api/v1/llm/native/"+chosen.ref+chosen.nativePath, chosen.ref, body)
	writer := &nativeErrorWriter{ResponseWriter: w, protocol: WireGenAI, call: call}
	defer writer.finish()
	h.NativeModel(writer, inner)
}

// validBAICVersion matches generalized Google API version segments and rejects "..".
func validBAICVersion(ver string) bool {
	return baicVersionPattern.MatchString(ver) && !strings.Contains(ver, "..")
}

// AccessPointBusinessAICode serves native Business AI Code location routes:
// POST|GET /ap/{apid}/{baicVersion}/projects/{gcpProject}/locations/{location}:{method}.
func (h *ConnectedHandler) AccessPointBusinessAICode(w http.ResponseWriter, r *http.Request) {
	fail := modelErrorWriter(WireGenAI)
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	r = h.captureManagedProcess(r)
	if !h.moduleEnabled("llmplex") {
		fail(w, r, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	ctx, release, ok := h.Drain.Acquire(r.Context())
	if !ok {
		w.Header().Set("Retry-After", drainRetryAfterHeader)
		fail(w, r, http.StatusServiceUnavailable, CodeServerDraining, drainRefusalMessage)
		return
	}
	defer release()
	r = r.WithContext(ctx)
	local, ok := accessPointLocalPath(r)
	if !ok {
		fail(w, r, http.StatusBadRequest, "INVALID_PATH", "invalid request path")
		return
	}
	pm := baicAccessPointLocationPath.FindStringSubmatch(local)
	if pm == nil {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Business AI Code operation")
		return
	}
	baicVersion := chi.URLParam(r, "baicVersion")
	if baicVersion == "" {
		baicVersion, _, _ = strings.Cut(strings.TrimPrefix(local, "/"), "/")
	}
	gcpProject := pm[1]
	if !validBAICVersion(baicVersion) || gcpProject == "." || strings.Contains(gcpProject, "..") || strings.Contains(chi.URLParam(r, "gcpProject"), "..") {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Business AI Code operation")
		return
	}
	reqLocation := pm[2]
	verb := pm[3]
	if baicVersion == "v1main" && (verb == "fetchConfig" || verb == "fetchLicenses" || verb == "selfAssignLicense") {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Business AI Code operation")
		return
	}
	if verb == "generateContent" || verb == "streamGenerateContent" {
		if r.Method != http.MethodPost {
			fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Business AI Code operation")
			return
		}
		maxBody := h.accessPointMaxModelBodyBytes(r.Context(), tenant, ap)
		data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || int64(len(data)) > maxBody {
			fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(maxBody))
			return
		}
		experience, err := bodyBusinessAICodeExperience(data)
		if err != nil {
			fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
			return
		}
		var entry *AccessPointModel
		for i := range ap.Models {
			if ap.Models[i].Name == experience {
				entry = &ap.Models[i]
			}
		}
		if entry == nil {
			unknownModel(h, w, r, tenant, call, experience, fail)
			return
		}
		entryMax := h.entryMaxModelBodyBytes(r.Context(), tenant, *entry)
		if int64(len(data)) > entryMax {
			fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(entryMax))
			return
		}
		if ap.QoS != nil && h.Quota == nil {
			fail(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
			return
		}
		in := accessPointClientRequest{protocol: WireBusinessAICode, local: local, data: data, name: experience, method: verb}
		if entry.routed() {
			h.serveRoutedModel(w, r, tenant, ap, call, *entry, in)
			return
		}
		inner, failure := h.accessPointBackendRequest(r, tenant, call, entry.primary(), in)
		if failure != nil {
			fail(w, r, failure.status, failure.code, failure.message)
			return
		}
		writer := &nativeErrorWriter{ResponseWriter: w, protocol: WireGenAI, call: call}
		defer writer.finish()
		h.ClientGateway(writer, inner)
		return
	}

	maxControl := h.maxControlBodyBytes()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxControl+1))
	if err != nil || int64(len(data)) > maxControl {
		fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds 1 MiB")
		return
	}
	var forwardBody []byte
	if len(data) > 0 {
		forwardBody = data
	}
	candidates := h.findBusinessAICodeOperationSurfaces(r.Context(), tenant, ap, r.Method, reqLocation, false, verb)
	h.serveBusinessAICodeControlCandidates(w, r, ap, call, candidates, forwardBody, fail)
}

// AccessPointBusinessAICodeGlobal serves GET /ap/{apid}/{baicVersion}:fetchLicenses.
func (h *ConnectedHandler) AccessPointBusinessAICodeGlobal(w http.ResponseWriter, r *http.Request) {
	fail := modelErrorWriter(WireGenAI)
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	r = h.captureManagedProcess(r)
	if !h.moduleEnabled("llmplex") {
		fail(w, r, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	if r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path {
		fail(w, r, http.StatusBadRequest, "INVALID_PATH", "invalid request path")
		return
	}
	gm := chi.URLParam(r, "baicGlobalMethod")
	ver, verb, hasColon := strings.Cut(gm, ":")
	if !hasColon || !validBAICVersion(ver) || ver == "v1main" || verb != "fetchLicenses" || r.Method != http.MethodGet {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported Business AI Code operation")
		return
	}
	maxControl := h.maxControlBodyBytes()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxControl+1))
	if err != nil || int64(len(data)) > maxControl {
		fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds 1 MiB")
		return
	}
	var forwardBody []byte
	if len(data) > 0 {
		forwardBody = data
	}
	candidates := h.findBusinessAICodeOperationSurfaces(r.Context(), tenant, ap, r.Method, "global", true, "fetchLicenses")
	h.serveBusinessAICodeControlCandidates(w, r, ap, call, candidates, forwardBody, fail)
}
