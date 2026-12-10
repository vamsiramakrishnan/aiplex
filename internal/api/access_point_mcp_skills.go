package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	sep2640ExtensionKey     = "io.modelcontextprotocol/skills"
	sep2640ResultType       = "complete"
	sep2640CacheScope       = "private"
	sep2640DefaultTTLMS     = 300000
	sep2640DefaultListLimit = 50
	sep2640MaxListLimit     = 200
)

type sep2640ManifestFile struct {
	Path     string `json:"path"`
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

type sep2640Manifest struct {
	Files []sep2640ManifestFile `json:"files"`
}

type sep2640Skill struct {
	Name        string          `json:"name"`
	URI         string          `json:"uri"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Version     string          `json:"version,omitempty"`
	Digest      string          `json:"digest,omitempty"`
	Manifest    sep2640Manifest `json:"manifest"`
	Meta        map[string]any  `json:"_meta,omitempty"`
}

type sep2640ListResult struct {
	Skills     []sep2640Skill `json:"skills"`
	NextCursor string         `json:"nextCursor,omitempty"`
	ResultType string         `json:"resultType"`
	TTLMS      int64          `json:"ttlMs"`
	CacheScope string         `json:"cacheScope"`
}

type sep2640GetResult struct {
	Skill      sep2640Skill `json:"skill"`
	ResultType string       `json:"resultType"`
	TTLMS      int64        `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

type sep2640ResourceContent struct {
	URI      string         `json:"uri"`
	MIMEType string         `json:"mimeType"`
	Text     string         `json:"text"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

type sep2640DirectoryEntry struct {
	Name     string `json:"name"`
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	SHA256   string `json:"sha256,omitempty"`
	Size     *int64 `json:"size,omitempty"`
}

type sep2640DirectoryResult struct {
	URI      string                  `json:"uri"`
	MIMEType string                  `json:"mimeType"`
	Entries  []sep2640DirectoryEntry `json:"entries"`
}

type projectedSkillFile struct {
	sep2640ManifestFile
	Content string
}

type projectedSkill struct {
	Skill sep2640Skill
	Files map[string]projectedSkillFile
	List  []projectedSkillFile
}

func sep2640MIMEType(relPath string) string {
	switch strings.ToLower(path.Ext(relPath)) {
	case ".md", ".markdown":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".toml":
		return "application/toml"
	case ".sh", ".bash":
		return "text/x-shellscript"
	case ".py":
		return "text/x-python"
	case ".js", ".mjs", ".cjs":
		return "text/javascript"
	case ".ts", ".mts", ".cts":
		return "text/typescript"
	case ".go":
		return "text/x-go"
	case ".rs":
		return "text/x-rust"
	case ".xml":
		return "application/xml"
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".csv":
		return "text/csv"
	case ".sql":
		return "application/sql"
	default:
		return "text/plain"
	}
}

func escapeYAMLDoubleQuoted(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" {
		return "skill"
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "skill"
	}
	return b.String()
}

func unquoteYAMLScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if v[0] == '"' && v[len(v)-1] == '"' {
			if unquoted, err := strconv.Unquote(v); err == nil {
				return strings.TrimSpace(unquoted)
			}
			return strings.TrimSpace(v[1 : len(v)-1])
		}
		if v[0] == '\'' && v[len(v)-1] == '\'' {
			inner := strings.ReplaceAll(v[1:len(v)-1], "''", "'")
			return strings.TrimSpace(inner)
		}
	}
	return v
}

func splitYAMLFrontmatter(content string) (frontmatter string, body string, lineEnding string, ok bool) {
	lineEnding = "\n"
	rest := content
	switch {
	case strings.HasPrefix(content, "---\r\n"):
		lineEnding = "\r\n"
		rest = content[len("---\r\n"):]
	case strings.HasPrefix(content, "---\n"):
		rest = content[len("---\n"):]
	default:
		return "", content, lineEnding, false
	}
	lines := strings.SplitAfter(rest, "\n")
	offset := 0
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "---" {
			fm := rest[:offset]
			after := ""
			if i+1 < len(lines) {
				after = strings.Join(lines[i+1:], "")
			}
			return fm, after, lineEnding, true
		}
		offset += len(line)
	}
	return "", content, lineEnding, false
}

func normalizeSkillEntrypointContent(sk *skillsplex.Skill, content string) string {
	slug := sk.ID
	fallbackDesc := strings.TrimSpace(sk.Description)
	if fallbackDesc == "" {
		fallbackDesc = strings.TrimSpace(sk.Name)
	}
	if fallbackDesc == "" {
		fallbackDesc = slug
	}

	fm, body, lineEnding, hasFM := splitYAMLFrontmatter(content)
	if !hasFM {
		return fmt.Sprintf("---\nname: %s\ndescription: \"%s\"\n---\n\n%s", slug, escapeYAMLDoubleQuoted(fallbackDesc), strings.TrimLeft(content, "\r\n"))
	}

	rawLines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(fm, "\r\n", "\n"), "\n"), "\n")
	var foundName, foundDesc string
	var hasBlockDesc bool
	nameIdx, descIdx := -1, -1
	for i, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		switch key {
		case "name":
			if nameIdx == -1 {
				nameIdx = i
				foundName = unquoteYAMLScalar(v)
			}
		case "description":
			if descIdx == -1 {
				descIdx = i
				val := strings.TrimSpace(v)
				if val == "|" || val == "|-" || val == ">" || val == ">-" {
					for j := i + 1; j < len(rawLines); j++ {
						if rawLines[j] == "" {
							continue
						}
						if rawLines[j][0] != ' ' && rawLines[j][0] != '\t' {
							break
						}
						if strings.TrimSpace(rawLines[j]) != "" {
							hasBlockDesc = true
							break
						}
					}
				} else {
					foundDesc = unquoteYAMLScalar(v)
				}
			}
		}
	}

	if foundName == slug && (foundDesc != "" || hasBlockDesc) {
		return content
	}

	if nameIdx >= 0 {
		rawLines[nameIdx] = "name: " + slug
	} else {
		rawLines = append([]string{"name: " + slug}, rawLines...)
		if descIdx >= 0 {
			descIdx++
		}
	}
	if foundDesc == "" && !hasBlockDesc {
		descLine := `description: "` + escapeYAMLDoubleQuoted(fallbackDesc) + `"`
		if descIdx >= 0 {
			rawLines[descIdx] = descLine
		} else {
			out := make([]string, 0, len(rawLines)+1)
			out = append(out, rawLines[0], descLine)
			if len(rawLines) > 1 {
				out = append(out, rawLines[1:]...)
			}
			rawLines = out
		}
	}
	filtered := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		if strings.TrimSpace(l) != "" {
			filtered = append(filtered, l)
		}
	}
	rebuilt := "---" + lineEnding + strings.Join(filtered, lineEnding) + lineEnding + "---" + lineEnding
	if body != "" {
		rebuilt += body
	}
	return rebuilt
}

func projectSEP2640Skill(sk *skillsplex.Skill, ver *skillsplex.SkillVersion) projectedSkill {
	filesCopy := make([]skillsplex.SkillFile, len(ver.Files))
	copy(filesCopy, ver.Files)

	hasEntrypoint := false
	for i := range filesCopy {
		if filesCopy[i].Path == skillsplex.SkillEntrypoint {
			filesCopy[i].Content = normalizeSkillEntrypointContent(sk, filesCopy[i].Content)
			hasEntrypoint = true
			break
		}
	}
	if !hasEntrypoint {
		filesCopy = append(filesCopy, skillsplex.SkillFile{
			Path:    skillsplex.SkillEntrypoint,
			Content: normalizeSkillEntrypointContent(sk, ""),
		})
	}

	sort.Slice(filesCopy, func(i, j int) bool {
		return filesCopy[i].Path < filesCopy[j].Path
	})

	manifestFiles := make([]sep2640ManifestFile, 0, len(filesCopy))
	projectedMap := make(map[string]projectedSkillFile, len(filesCopy))
	projectedList := make([]projectedSkillFile, 0, len(filesCopy))
	for _, f := range filesCopy {
		sum := sha256.Sum256([]byte(f.Content))
		mf := sep2640ManifestFile{
			Path:     f.Path,
			URI:      "skill://" + sk.ID + "/" + f.Path,
			MIMEType: sep2640MIMEType(f.Path),
			SHA256:   "sha256:" + hex.EncodeToString(sum[:]),
			Size:     int64(len(f.Content)),
		}
		pf := projectedSkillFile{
			sep2640ManifestFile: mf,
			Content:             f.Content,
		}
		manifestFiles = append(manifestFiles, mf)
		projectedMap[f.Path] = pf
		projectedList = append(projectedList, pf)
	}

	desc := strings.TrimSpace(sk.Description)
	if desc == "" {
		desc = strings.TrimSpace(sk.Name)
	}
	skillMeta := map[string]any{
		"io.aiplex/version": ver.Version,
		"io.aiplex/digest":  ver.Digest,
	}
	return projectedSkill{
		Skill: sep2640Skill{
			Name:        sk.ID,
			URI:         "skill://" + sk.ID,
			Title:       sk.Name,
			Description: desc,
			Version:     ver.Version,
			Digest:      ver.Digest,
			Manifest:    sep2640Manifest{Files: manifestFiles},
			Meta:        skillMeta,
		},
		Files: projectedMap,
		List:  projectedList,
	}
}

func validateSkillURIRemainder(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "skill://") {
		return "", false
	}
	rest := strings.TrimPrefix(raw, "skill://")
	if rest == "" {
		return "", false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c < 0x20 || c == 0x7f {
			return "", false
		}
		switch c {
		case '?', '#', '\\', '@', ':', '%':
			return "", false
		}
	}
	if strings.Contains(rest, "//") {
		return "", false
	}
	return rest, true
}

func parseSkillFileURI(raw string) (slug string, relPath string, ok bool) {
	rest, valid := validateSkillURIRemainder(raw)
	if !valid {
		return "", "", false
	}
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash == len(rest)-1 {
		return "", "", false
	}
	slug, relPath = rest[:slash], rest[slash+1:]
	if !skillsplex.ValidSlug(slug) {
		return "", "", false
	}
	if strings.HasSuffix(relPath, "/") {
		return "", "", false
	}
	if err := skillsplex.ValidateCleanPath(relPath); err != nil {
		return "", "", false
	}
	return slug, relPath, true
}

func parseSkillDirURI(raw string) (slug string, dirPath string, ok bool) {
	rest, valid := validateSkillURIRemainder(raw)
	if !valid {
		return "", "", false
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		if !skillsplex.ValidSlug(rest) {
			return "", "", false
		}
		return rest, "", true
	}
	if slash == 0 || slash == len(rest)-1 {
		return "", "", false
	}
	slug, dirPath = rest[:slash], rest[slash+1:]
	if !skillsplex.ValidSlug(slug) {
		return "", "", false
	}
	if strings.HasSuffix(dirPath, "/") {
		return "", "", false
	}
	if err := skillsplex.ValidateCleanPath(dirPath); err != nil {
		return "", "", false
	}
	return slug, dirPath, true
}

func encodeSkillCursor(lastSlug string) string {
	return base64.RawURLEncoding.EncodeToString([]byte("after:" + lastSlug))
}

func decodeSkillCursor(cursor string) (string, bool) {
	if cursor == "" {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", false
	}
	slug, ok := strings.CutPrefix(string(raw), "after:")
	if !ok || !skillsplex.ValidSlug(slug) {
		return "", false
	}
	return slug, true
}

func decodeMCPParams(rawParams json.RawMessage, dst any) (bool, string) {
	if len(bytes.TrimSpace(rawParams)) == 0 || bytes.Equal(bytes.TrimSpace(rawParams), []byte("null")) {
		return true, ""
	}
	decoder := json.NewDecoder(bytes.NewReader(rawParams))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return false, "invalid params: " + err.Error()
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return false, "invalid params: trailing data"
	}
	return true, ""
}

func (h *ConnectedHandler) writeMCPSkillsError(w http.ResponseWriter, id json.RawMessage, err error) {
	switch {
	case errors.Is(err, sharing.ErrUnauthorized):
		writeRPCError(w, http.StatusUnauthorized, id, rpcInvalidRequest, "UNAUTHENTICATED", "verified identity required", nil)
	case errors.Is(err, sharing.ErrForbidden), errors.Is(err, skillsplex.ErrForbidden):
		code := "SHARE_ACCESS_DENIED"
		if strings.HasSuffix(err.Error(), ": quarantined") || strings.Contains(err.Error(), "is quarantined") {
			code = "TRUST_POLICY_DENIED"
		}
		writeRPCError(w, http.StatusOK, id, toolexec.RPCForbidden, code, err.Error(), nil)
	case errors.Is(err, skillsplex.ErrNotFound), errors.Is(err, resources.ErrNotFound), errors.Is(err, skillsplex.ErrVersionNotFound):
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "SKILL_NOT_FOUND", "skill not found", nil)
	default:
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "STORE_UNAVAILABLE", "skill registry unavailable", nil)
	}
}

func (h *ConnectedHandler) authorizeMCPSkill(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	call *accessPointCall,
	ap AccessPoint,
	id json.RawMessage,
	slug string,
	op string,
) (*http.Request, sharing.Caller, *skillsplex.Skill, *skillsplex.SkillVersion, string, bool) {
	r = r.WithContext(withStepUpScope(withAccessPointCall(r.Context(), call)))
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		h.writeMCPSkillsError(w, id, err)
		return r, sharing.Caller{}, nil, nil, "", false
	}
	svc := h.skillsPlexService()
	if svc == nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "STORE_UNAVAILABLE", "skill registry unavailable", nil)
		return r, caller, nil, nil, "", false
	}
	sk, ver, err := svc.GetBundle(r.Context(), caller, slug, "", h.skillTierLookup(tenant))
	if err != nil {
		h.writeMCPSkillsError(w, id, err)
		return r, caller, nil, nil, "", false
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if err != nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "STORE_UNAVAILABLE", "skill trust evaluation unavailable", nil)
		return r, caller, nil, nil, "", false
	}
	allowed, _, errClass, denyMsg := h.checkSkillTrustAndLocalRules(r.Context(), caller, sk, ver, sum, ap.MinSkillTrustTier, &ap)
	if !allowed {
		if errClass == toolpolicy.ClassError || errClass == "access_policy_unavailable" {
			code := "ACCESS_POINT_UNAVAILABLE"
			if errClass == "access_policy_unavailable" {
				code = "ACCESS_POLICY_UNAVAILABLE"
			}
			writeRPCError(w, http.StatusOK, id, rpcInternalError, code, denyMsg, nil)
			return r, caller, nil, nil, "", false
		}
		_, code := trustOrAccessPolicyHTTPError(errClass)
		writeRPCError(w, http.StatusOK, id, toolexec.RPCForbidden, code, denyMsg, nil)
		return r, caller, nil, nil, "", false
	}
	approvedID, ch, polErr := h.evaluateSkillAccessPolicyWithStepUp(r.Context(), r, tenant, caller, skillAccessPolicyFacts(sk, sum), ver.Version, ver.Digest, op, &ap, nil)
	if polErr != nil {
		for k, v := range polErr.Headers {
			if strings.TrimSpace(k) != "" && v != "" {
				w.Header().Set(k, v)
			}
		}
		var data map[string]any
		if ch != nil {
			data = map[string]any{
				"elevation_id":  ch.ElevationID,
				"policy_id":     ch.PolicyID,
				"expires_at":    ch.ExpiresAt,
				"canonical_uri": ch.CanonicalURI,
			}
			if ch.RuleID != "" {
				data["rule_id"] = ch.RuleID
			}
		}
		rpcCode := toolexec.RPCForbidden
		if polErr.Status == http.StatusServiceUnavailable {
			rpcCode = rpcInternalError
		}
		writeRPCError(w, http.StatusOK, id, rpcCode, polErr.Code, polErr.Message, data)
		return r, caller, nil, nil, "", false
	}
	return r, caller, sk, ver, approvedID, true
}

func (h *ConnectedHandler) mcpSkillsList(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, id, rawParams json.RawMessage) {
	var params struct {
		Cursor *string         `json:"cursor"`
		Limit  *int            `json:"limit"`
		Meta   json.RawMessage `json:"_meta"`
	}
	if ok, msg := decodeMCPParams(rawParams, &params); !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", msg, nil)
		return
	}
	if _, metaOK := validMCPMeta(params.Meta); !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	limit := sep2640DefaultListLimit
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > sep2640MaxListLimit {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", fmt.Sprintf("limit must be between 1 and %d", sep2640MaxListLimit), nil)
			return
		}
		limit = *params.Limit
	}
	var afterSlug string
	if params.Cursor != nil {
		decoded, ok := decodeSkillCursor(*params.Cursor)
		if !ok {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "invalid cursor", nil)
			return
		}
		afterSlug = decoded
	}

	r = r.WithContext(withAccessPointCall(r.Context(), call))
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		h.writeMCPSkillsError(w, id, err)
		return
	}
	svc := h.skillsPlexService()
	if svc == nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "STORE_UNAVAILABLE", "skill registry unavailable", nil)
		return
	}
	skillRules, err := toolpolicy.CompileCached(ap.SkillRules)
	if err != nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "ACCESS_POINT_UNAVAILABLE", "access point skill policy rules are invalid", nil)
		return
	}
	views, err := h.listVisibleSkillViews(r.Context(), tenant, caller, skillsplex.ListFilter{}, "", "", &ap, skillRules)
	if err != nil {
		h.writeMCPSkillsError(w, id, err)
		return
	}

	sort.Slice(views, func(i, j int) bool {
		return views[i].ID < views[j].ID
	})

	tierLookup := h.skillTierLookup(tenant)
	outSkills := make([]sep2640Skill, 0, min(limit+1, len(views)))
	for _, view := range views {
		if afterSlug != "" && view.ID <= afterSlug {
			continue
		}
		sk, ver, gErr := svc.GetBundle(r.Context(), caller, view.ID, view.Version, tierLookup)
		if gErr != nil {
			if errors.Is(gErr, sharing.ErrForbidden) || errors.Is(gErr, skillsplex.ErrForbidden) || errors.Is(gErr, skillsplex.ErrNotFound) || errors.Is(gErr, skillsplex.ErrVersionNotFound) {
				continue
			}
			h.writeMCPSkillsError(w, id, gErr)
			return
		}
		allowed, _, errClass, denyMsg := h.checkSkillTrustAndLocalRules(r.Context(), caller, sk, ver, view.Trust, ap.MinSkillTrustTier, &ap)
		if !allowed {
			if errClass == toolpolicy.ClassError || errClass == "access_policy_unavailable" {
				code := "ACCESS_POINT_UNAVAILABLE"
				if errClass == "access_policy_unavailable" {
					code = "ACCESS_POLICY_UNAVAILABLE"
				}
				writeRPCError(w, http.StatusOK, id, rpcInternalError, code, denyMsg, nil)
				return
			}
			continue
		}
		outSkills = append(outSkills, projectSEP2640Skill(sk, ver).Skill)
		if len(outSkills) > limit {
			break
		}
	}
	nextCursor := ""
	if len(outSkills) > limit {
		nextCursor = encodeSkillCursor(outSkills[limit-1].Name)
		outSkills = outSkills[:limit]
	}
	writeRPCResult(w, http.StatusOK, id, sep2640ListResult{
		Skills:     outSkills,
		NextCursor: nextCursor,
		ResultType: sep2640ResultType,
		TTLMS:      sep2640DefaultTTLMS,
		CacheScope: sep2640CacheScope,
	})
}

func (h *ConnectedHandler) mcpSkillsGet(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, id, rawParams json.RawMessage) {
	var params struct {
		Name string          `json:"name"`
		URI  string          `json:"uri"`
		Meta json.RawMessage `json:"_meta"`
	}
	if ok, msg := decodeMCPParams(rawParams, &params); !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", msg, nil)
		return
	}
	if _, metaOK := validMCPMeta(params.Meta); !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	slug := strings.TrimSpace(params.Name)
	uriSlug := ""
	if strings.TrimSpace(params.URI) != "" {
		parsedSlug, dirPath, ok := parseSkillDirURI(params.URI)
		if !ok || dirPath != "" {
			writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "uri must be a canonical skill://<slug> URI", nil)
			return
		}
		uriSlug = parsedSlug
	}
	if slug == "" {
		slug = uriSlug
	}
	if slug == "" || (uriSlug != "" && slug != uriSlug) || !skillsplex.ValidSlug(slug) {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "skills/get requires a valid name or skill://<slug> uri", nil)
		return
	}

	_, _, sk, ver, _, ok := h.authorizeMCPSkill(w, r, tenant, call, ap, id, slug, "skills/get")
	if !ok {
		return
	}
	proj := projectSEP2640Skill(sk, ver)
	writeRPCResult(w, http.StatusOK, id, sep2640GetResult{
		Skill:      proj.Skill,
		ResultType: sep2640ResultType,
		TTLMS:      sep2640DefaultTTLMS,
		CacheScope: sep2640CacheScope,
	})
}

func writeMCPQuotaError(w http.ResponseWriter, id json.RawMessage, err error, attemptID string) {
	if attemptID != "" {
		w.Header().Set(execution.AttemptHeader, attemptID)
	}
	rpcCode := rpcInternalError
	refusal := "QUOTA_UNAVAILABLE"
	message := "quota admission unavailable"
	data := map[string]any{
		"reason": strings.ToLower(refusal),
	}
	var failure *execution.StatusError
	if errors.As(err, &failure) {
		refusal = failure.Code
		message = failure.Message
		data["reason"] = strings.ToLower(refusal)
		for k, v := range failure.Headers {
			if strings.TrimSpace(k) != "" && v != "" {
				w.Header().Set(k, v)
			}
		}
		if elevID := failure.Headers[elevationHeaderID]; elevID != "" {
			data["elevation_id"] = elevID
		}
		if failure.RetryAfter > 0 {
			seconds := int64(failure.RetryAfter.Seconds())
			if failure.RetryAfter%1_000_000_000 != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		}
		switch failure.Status {
		case http.StatusTooManyRequests:
			rpcCode = rpcQuotaExceeded
		case http.StatusForbidden:
			rpcCode = toolexec.RPCForbidden
		case http.StatusBadRequest:
			rpcCode = rpcInvalidParams
		}
	}
	writeRPCError(w, http.StatusOK, id, rpcCode, refusal, message, data)
}

func (h *ConnectedHandler) mcpSkillsResourceRead(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, id, rawParams json.RawMessage) {
	var params struct {
		URI  string          `json:"uri"`
		Meta json.RawMessage `json:"_meta"`
	}
	if ok, msg := decodeMCPParams(rawParams, &params); !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", msg, nil)
		return
	}
	if _, metaOK := validMCPMeta(params.Meta); !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	slug, relPath, ok := parseSkillFileURI(params.URI)
	if !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "resources/read on aggregate MCP requires a clean skill://<slug>/<path> URI", nil)
		return
	}

	r, caller, sk, ver, approvedID, ok := h.authorizeMCPSkill(w, r, tenant, call, ap, id, slug, "skills/mcp_read")
	if !ok {
		return
	}
	// Fail closed on missing QoS quota engine before probing file presence (no file-existence oracle).
	if ap.QoS != nil && h.Quota == nil {
		writeRPCError(w, http.StatusOK, id, rpcInternalError, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured", map[string]any{"reason": "quota_unavailable"})
		return
	}

	proj := projectSEP2640Skill(sk, ver)
	pf, exists := proj.Files[relPath]
	if !exists {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "RESOURCE_NOT_FOUND", fmt.Sprintf("skill resource %q not found", params.URI), nil)
		return
	}

	r, _ = ensureRequestID(r)
	skillName := sk.ID
	if sk.Name != "" {
		skillName = sk.Name
	}

	sink := newBufferedResponseWriter()
	var quotaErr error
	var attemptID string
	func() {
		bw, _, usage := h.beginUsage(sink, r, tenant, usageledger.PlaneSkills, sk.ID)
		defer usage.finish()
		usage.set(func(rec *usageledger.Record) {
			rec.Provider = "aiplex-skills"
			rec.Operation = "skills/mcp_read"
			rec.SkillName = skillName
			rec.ResourceVersion = ver.Version
			rec.ResourceDigest = ver.Digest
			if rec.CallerKind == "" {
				rec.CallerKind = caller.CallerKind
			}
			if rec.PrincipalID == "" {
				rec.PrincipalID = caller.PrincipalID
			}
		})
		if approvedID != "" {
			usage.setApprovalID(approvedID)
		}
		if h.Quota == nil {
			usage.uncosted()
			bw.WriteHeader(http.StatusOK)
			return
		}
		rawLease, prepErr := h.prepareSkillQuotaLeaseForOperation(r.Context(), r, tenant, caller, nil, sk, ver, ap.MinSkillTrustTier, &ap, relPath, "skills/mcp_read")
		if prepErr != nil {
			quotaErr = prepErr
			usage.noteError(prepErr)
			bw.WriteHeader(quotaErrorStatus(prepErr))
			return
		}
		attemptID, quotaErr = settleSkillQuotaLease(r.Context(), usage, rawLease, sk, ver)
		if quotaErr != nil {
			bw.WriteHeader(quotaErrorStatus(quotaErr))
			return
		}
		bw.WriteHeader(http.StatusOK)
	}()
	h.flushLedger()
	if quotaErr != nil {
		writeMCPQuotaError(w, id, quotaErr, attemptID)
		return
	}
	if attemptID != "" {
		w.Header().Set(execution.AttemptHeader, attemptID)
	}

	writeRPCResult(w, http.StatusOK, id, map[string]any{
		"contents": []sep2640ResourceContent{{
			URI:      pf.URI,
			MIMEType: pf.MIMEType,
			Text:     pf.Content,
			Meta: map[string]any{
				"sha256":            pf.SHA256,
				"size":              pf.Size,
				"io.aiplex/version": ver.Version,
				"io.aiplex/digest":  ver.Digest,
			},
		}},
	})
}

func (h *ConnectedHandler) mcpResourcesDirectoryRead(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, id, rawParams json.RawMessage) {
	var params struct {
		URI  string          `json:"uri"`
		Meta json.RawMessage `json:"_meta"`
	}
	if ok, msg := decodeMCPParams(rawParams, &params); !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", msg, nil)
		return
	}
	if _, metaOK := validMCPMeta(params.Meta); !metaOK {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "params._meta must be an object", nil)
		return
	}
	slug, dirPath, ok := parseSkillDirURI(params.URI)
	if !ok {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "INVALID_PARAMS", "resources/directory/read requires a clean skill://<slug> or skill://<slug>/<dir> URI", nil)
		return
	}

	_, _, sk, ver, _, ok := h.authorizeMCPSkill(w, r, tenant, call, ap, id, slug, "resources/directory/read")
	if !ok {
		return
	}

	proj := projectSEP2640Skill(sk, ver)
	prefix := ""
	if dirPath != "" {
		prefix = dirPath + "/"
	}

	seenDirs := map[string]struct{}{}
	entries := make([]sep2640DirectoryEntry, 0)
	for _, pf := range proj.List {
		if prefix != "" && !strings.HasPrefix(pf.Path, prefix) {
			continue
		}
		rest := strings.TrimPrefix(pf.Path, prefix)
		if rest == "" {
			continue
		}
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			subName := rest[:idx]
			if _, seen := seenDirs[subName]; seen {
				continue
			}
			seenDirs[subName] = struct{}{}
			subRel := prefix + subName
			entries = append(entries, sep2640DirectoryEntry{
				Name:     subName,
				URI:      "skill://" + sk.ID + "/" + subRel,
				MIMEType: "inode/directory",
			})
			continue
		}
		sz := pf.Size
		entries = append(entries, sep2640DirectoryEntry{
			Name:     rest,
			URI:      pf.URI,
			MIMEType: pf.MIMEType,
			SHA256:   pf.SHA256,
			Size:     &sz,
		})
	}

	if dirPath != "" && len(entries) == 0 {
		writeRPCError(w, http.StatusOK, id, rpcInvalidParams, "RESOURCE_NOT_FOUND", fmt.Sprintf("skill directory %q not found", params.URI), nil)
		return
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})

	dirURI := "skill://" + sk.ID
	if dirPath != "" {
		dirURI += "/" + dirPath
	}
	writeRPCResult(w, http.StatusOK, id, sep2640DirectoryResult{
		URI:      dirURI,
		MIMEType: "inode/directory",
		Entries:  entries,
	})
}
