package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Branchyard (a tool that runs several coding agents, each on its own git
// branch, behind a model gateway) takes its backends from the [models] tables
// of branchyard.toml. An AIPlex access point becomes a backend there: one per
// wire, marked control_plane = "aiplex", reached with a token Branchyard reads
// from the variable named in [secrets]. The tables written here are the ones
// in docs/branchyard.md.

// BranchyardFile is the default file name, read from the working directory.
const BranchyardFile = "branchyard.toml"

const (
	byWireAnthropic      = "anthropic"
	byWireOpenAI         = "openai"
	byWireGenAI          = "genai"
	byWireBusinessAICode = "google-businessaicode"
	bySecretName         = "aiplex"
	byControlPlane       = "aiplex"
)

var byBackendOrder = []string{byWireAnthropic, byWireOpenAI, byWireGenAI, byWireBusinessAICode}

// byProtocols maps the wire protocols an access point reports to the API
// Branchyard's gateway speaks. Anything else is not written.
var byProtocols = map[string]string{
	"anthropic-messages":      byWireAnthropic,
	"openai-chat-completions": byWireOpenAI,
	"openai-responses":        byWireOpenAI,
	"google-genai":            byWireGenAI,
	"google-businessaicode":   byWireBusinessAICode,
}

func branchyardBackendName(apID, api string) string {
	slug := strings.ReplaceAll(apID, ".", "_")
	candidate := "aiplex-" + slug + "-" + api
	if slug == apID && len(candidate) <= 64 {
		return candidate
	}
	sum := sha256.Sum256([]byte(apID))
	hash := hex.EncodeToString(sum[:4])
	maxSlug := 64 - len("aiplex-") - 1 - len(hash) - 1 - len(api)
	if maxSlug < 0 {
		maxSlug = 0
	}
	if len(slug) > maxSlug {
		slug = slug[:maxSlug]
	}
	trimmed := strings.TrimRight(slug, "-_")
	if trimmed == "" {
		trimmed = "ap"
	}
	return "aiplex-" + trimmed + "-" + hash + "-" + api
}

func validTokenProxyContext(ctx string) bool {
	return strings.TrimSpace(ctx) != "" &&
		strings.IndexFunc(ctx, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func validTokenProxyBinary(bin string) bool {
	return strings.TrimSpace(bin) != "" && !strings.ContainsRune(bin, 0)
}

type byBackend struct {
	name          string
	api           string
	url           string
	accessPoint   string
	tokenHelper   bool
	turnToken     bool
	audience      string
	helperContext string
	helperBinary  string
}

type byRoute struct{ model, backend, api string }

// byTables is what the access point asks for: backends and routes in a fixed
// order, optional telemetry routing, optional skills backend, auth mode, and what was left out.
type byTables struct {
	backends         []byBackend
	routes           []byRoute
	notWritten       []string
	accessPoint      string
	tokenHelper      bool
	turnToken        bool
	skillsOnly       bool
	audience         string
	telemetryBackend string
	skillsBackend    string
}

func (b byBackend) fields() map[string]any {
	if b.turnToken {
		return map[string]any{
			"api":           b.api,
			"url":           b.url,
			"auth":          "turn-token",
			"audience":      b.audience,
			"control_plane": byControlPlane,
		}
	}
	if b.tokenHelper {
		tp := map[string]any{"access_point": b.accessPoint}
		if b.helperContext != "" {
			tp["context"] = b.helperContext
		}
		if b.helperBinary != "" {
			tp["binary"] = b.helperBinary
		}
		return map[string]any{
			"api":           b.api,
			"url":           b.url,
			"auth":          "token-proxy",
			"token_proxy":   tp,
			"control_plane": byControlPlane,
		}
	}
	return map[string]any{"api": b.api, "url": b.url, "key": bySecretName, "control_plane": byControlPlane}
}

func (r byRoute) fields() map[string]any {
	return map[string]any{"model": r.model, "backends": []any{r.backend}}
}

func (t *byTables) backend(name string) (byBackend, bool) {
	for _, b := range t.backends {
		if b.name == name {
			return b, true
		}
	}
	return byBackend{}, false
}

func trimAfterAccessPoint(raw, apSuffix string) string {
	u := strings.TrimRight(raw, "/")
	if u == "" || strings.HasSuffix(u, apSuffix) {
		return u
	}
	if idx := strings.LastIndexByte(u, '/'); idx > 0 {
		ver := u[idx+1:]
		prefix := u[:idx]
		if strings.HasSuffix(prefix, apSuffix) && strings.HasPrefix(ver, "v") {
			return prefix
		}
	}
	return u
}

func resolveBranchyardBaseURL(c *aiplex.AccessPointConnect) string {
	apSuffix := "/ap/" + c.AccessPointID
	for _, cand := range []string{
		strings.TrimRight(c.BaseURLs["anthropic"], "/"),
		strings.TrimSuffix(strings.TrimRight(c.BaseURLs["openai"], "/"), "/v1"),
		strings.TrimRight(c.BaseURLs["genai"], "/"),
		trimAfterAccessPoint(c.BaseURLs["businessaicode"], apSuffix),
	} {
		if cand != "" && strings.HasSuffix(cand, apSuffix) {
			return cand
		}
	}
	return strings.TrimRight(c.BaseURLs["anthropic"], "/")
}

func resolveBranchyardSkillsBaseURL(c *aiplex.AccessPointConnect) string {
	apSuffix := "/ap/" + c.AccessPointID
	for _, cand := range []string{
		strings.TrimSuffix(strings.TrimRight(c.SkillsURL, "/"), "/skills"),
		strings.TrimSuffix(strings.TrimRight(c.MCPURL, "/"), "/mcp"),
	} {
		if cand != "" && strings.HasSuffix(cand, apSuffix) {
			return cand
		}
	}
	return resolveBranchyardBaseURL(c)
}

func validateBranchyardOptions(o Options) (useTokenHelper, useTurnToken bool, audience string, err error) {
	if o.Model != "" {
		return false, false, "", fmt.Errorf("--model does not apply to branchyard: its routes name every model the access point offers on each wire")
	}
	if o.Telemetry != "" && !o.isTelemetryAIPlex() {
		return false, false, "", fmt.Errorf("--with-telemetry for branchyard only accepts %q (got %q)", TelemetryAIPlex, o.Telemetry)
	}
	if p := strings.ToLower(strings.TrimSpace(o.TelemetryProtocol)); p != "" {
		if !o.isTelemetryAIPlex() {
			return false, false, "", fmt.Errorf("--telemetry-protocol requires --with-telemetry %s", TelemetryAIPlex)
		}
		if p != "http" {
			return false, false, "", fmt.Errorf("branchyard [models.telemetry] speaks http/protobuf only (--telemetry-protocol http)")
		}
	}
	authMode := strings.ToLower(strings.TrimSpace(o.AuthMode))
	switch authMode {
	case "", "key", "token-proxy", "turn-token":
	default:
		return false, false, "", fmt.Errorf("--auth for branchyard must be key, token-proxy, or turn-token (got %q)", o.AuthMode)
	}
	useTokenHelper = o.TokenHelper || authMode == "token-proxy"
	useTurnToken = authMode == "turn-token"
	if useTurnToken && o.TokenHelper {
		return false, false, "", fmt.Errorf("--auth turn-token cannot be combined with --token-helper")
	}
	if authMode == "key" && o.TokenHelper {
		return false, false, "", fmt.Errorf("--auth key cannot be combined with --token-helper")
	}
	audience = strings.TrimSpace(o.Audience)
	if !useTurnToken && audience != "" {
		return false, false, "", fmt.Errorf("--audience only applies with --auth turn-token")
	}
	if useTurnToken && audience == "" {
		return false, false, "", fmt.Errorf("--auth turn-token requires --audience (the audience bound in `aiplex agents identity bind ... --preset branchyard`)")
	}
	return useTokenHelper, useTurnToken, audience, nil
}

func collectBranchyardRoutes(c *aiplex.AccessPointConnect, t *byTables) (map[string]bool, error) {
	have := map[string]bool{}
	skipped := map[string][]string{}
	for _, m := range c.Models {
		hasGenAI := false
		for _, p := range m.Protocols {
			if p == "google-genai" {
				hasGenAI = true
				break
			}
		}
		seen := map[string]bool{}
		for _, p := range m.Protocols {
			if p == "google-businessaicode" && hasGenAI {
				continue
			}
			api, ok := byProtocols[p]
			if !ok {
				skipped[p] = append(skipped[p], m.Name)
				continue
			}
			if seen[api] {
				continue
			}
			seen[api] = true
			if strings.ContainsAny(m.Name, "*?") {
				return nil, fmt.Errorf("model %q contains a glob character, which a Branchyard route would read as a pattern; rename it in the access point", m.Name)
			}
			have[api] = true
			t.routes = append(t.routes, byRoute{model: m.Name, api: api, backend: branchyardBackendName(c.AccessPointID, api)})
		}
	}
	protocols := make([]string, 0, len(skipped))
	for p := range skipped {
		protocols = append(protocols, p)
	}
	sort.Strings(protocols)
	for _, p := range protocols {
		t.notWritten = append(t.notWritten, fmt.Sprintf("not written: %s (models: %s): Branchyard's gateway speaks Anthropic, OpenAI, Google GenAI and Business AI Code APIs", p, strings.Join(skipped[p], ", ")))
	}
	return have, nil
}

func branchyardTables(c *aiplex.AccessPointConnect, o Options) (*byTables, error) {
	useTokenHelper, useTurnToken, audience, err := validateBranchyardOptions(o)
	if err != nil {
		return nil, err
	}
	t := &byTables{accessPoint: c.AccessPointID, tokenHelper: useTokenHelper, turnToken: useTurnToken, audience: audience}
	have, err := collectBranchyardRoutes(c, t)
	if err != nil {
		return nil, err
	}
	skillsOnly := len(have) == 0 && len(c.Models) == 0 && (c.SkillsURL != "" || (o.WithSkills && c.MCPURL != ""))
	if len(have) == 0 && !skillsOnly {
		return nil, fmt.Errorf("access point %s offers no model on a wire Branchyard's gateway speaks (Anthropic Messages, OpenAI Chat Completions, OpenAI Responses, Google GenAI, Business AI Code); nothing to write. %s", c.AccessPointID, strings.Join(t.notWritten, "; "))
	}
	if useTokenHelper {
		if len(c.AccessPointID) > 64 {
			return nil, fmt.Errorf("access point ID %q (%d characters) exceeds the 64-character limit of Branchyard's token_proxy.access_point and `aiplex auth token-proxy`; shorten the access point ID or omit --token-helper", c.AccessPointID, len(c.AccessPointID))
		}
		if o.HelperContext != "" && !validTokenProxyContext(o.HelperContext) {
			return nil, fmt.Errorf("CLI context %q cannot be written to Branchyard token_proxy.context (must not be empty or contain whitespace)", o.HelperContext)
		}
	}
	base := resolveBranchyardBaseURL(c)
	if skillsOnly {
		base = resolveBranchyardSkillsBaseURL(c)
	}
	if !strings.HasSuffix(base, "/ap/"+c.AccessPointID) {
		return nil, fmt.Errorf("access point %s reports no base URL ending in /ap/%s; see `aiplex connect %s`", c.AccessPointID, c.AccessPointID, c.AccessPointID)
	}
	makeBackend := func(suffix, api string) byBackend {
		b := byBackend{
			name:        branchyardBackendName(c.AccessPointID, suffix),
			api:         api,
			url:         base,
			accessPoint: c.AccessPointID,
			tokenHelper: useTokenHelper,
			turnToken:   useTurnToken,
			audience:    audience,
		}
		if useTokenHelper {
			b.helperContext = o.HelperContext
		}
		return b
	}
	if skillsOnly {
		b := makeBackend("skills", byWireOpenAI)
		t.backends = append(t.backends, b)
		t.skillsOnly = true
		t.skillsBackend = b.name
	} else {
		for _, api := range byBackendOrder {
			if have[api] {
				t.backends = append(t.backends, makeBackend(api, api))
			}
		}
		if o.WithSkills {
			t.skillsBackend = t.backends[0].name
		}
	}
	if o.isTelemetryAIPlex() {
		t.telemetryBackend = t.backends[0].name
	}
	return t, nil
}

func (b byBackend) text() string {
	if b.turnToken {
		return "[models.backends." + tomlKey(b.name) + "]\napi = " + tomlString(b.api) + "\nurl = " + tomlString(b.url) +
			"\nauth = \"turn-token\"\naudience = " + tomlString(b.audience) + "\ncontrol_plane = " + tomlString(byControlPlane) + "\n"
	}
	if b.tokenHelper {
		tpParts := []string{"access_point = " + tomlString(b.accessPoint)}
		if b.helperContext != "" {
			tpParts = append(tpParts, "context = "+tomlString(b.helperContext))
		}
		if b.helperBinary != "" {
			tpParts = append(tpParts, "binary = "+tomlString(b.helperBinary))
		}
		return "[models.backends." + tomlKey(b.name) + "]\napi = " + tomlString(b.api) + "\nurl = " + tomlString(b.url) +
			"\nauth = \"token-proxy\"\ntoken_proxy = { " + strings.Join(tpParts, ", ") + " }\ncontrol_plane = " + tomlString(byControlPlane) + "\n"
	}
	return "[models.backends." + tomlKey(b.name) + "]\napi = " + tomlString(b.api) + "\nurl = " + tomlString(b.url) +
		"\nkey = " + tomlString(bySecretName) + "\ncontrol_plane = " + tomlString(byControlPlane) + "\n"
}

func (r byRoute) text() string {
	return "[[models.routes]]\nmodel = " + tomlString(r.model) + "\nbackends = [" + tomlString(r.backend) + "]\n"
}

func (t *byTables) telemetryText() string {
	if t.telemetryBackend == "" {
		return ""
	}
	return "[models.telemetry]\nbackend = " + tomlString(t.telemetryBackend) + "\nprotocol = \"http/protobuf\"\n"
}

func (t *byTables) telemetryFields() map[string]any {
	return map[string]any{"backend": t.telemetryBackend, "protocol": "http/protobuf"}
}

func (t *byTables) skillsText() string {
	if t.skillsBackend == "" {
		return ""
	}
	return "[skills]\nbackend = " + tomlString(t.skillsBackend) + "\n"
}

func (t *byTables) needsSecret() bool {
	return !t.tokenHelper && !t.turnToken
}

const bySecretsText = "[secrets]\n" + bySecretName + " = \"" + TokenEnv + "\"\n"

// text is the whole fragment, as printed.
func (t *byTables) text() string {
	var parts []string
	if t.needsSecret() {
		parts = append(parts, bySecretsText)
	}
	for _, b := range t.backends {
		parts = append(parts, b.text())
	}
	if tel := t.telemetryText(); tel != "" {
		parts = append(parts, tel)
	}
	if sk := t.skillsText(); sk != "" {
		parts = append(parts, sk)
	}
	for _, r := range t.routes {
		parts = append(parts, r.text())
	}
	return strings.Join(parts, "\n")
}

const branchyardGatewayStep = "put branches on the model gateway: `by run --model-gateway ...`, or set `[models] allow = [\"*\"]` in branchyard.toml (newer Branchyard defaults to routing through AIPlex automatically once an AIPlex backend is configured)"

var (
	varName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	upperName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
)

// validSecretRef reports whether a [secrets] value is a reference as Branchyard
// reads it: a variable name, or "@" and a path.
func validSecretRef(v string) bool {
	if strings.HasPrefix(v, "@") {
		return len(v) > 1 && !strings.ContainsAny(v, "\x00\r\n")
	}
	return varName.MatchString(v)
}

// safeToPrintRef: a path or the conventional upper-case name. A name in any
// other form could be a token pasted by mistake, so it is never printed.
func safeToPrintRef(v string) bool {
	return strings.HasPrefix(v, "@") || upperName.MatchString(v)
}

func branchyardRemainingFor(t *byTables, ref string) []string {
	if t.turnToken {
		return []string{
			"bind your Branchyard server tenant to an AIPlex agent with `aiplex agents identity bind <agent> by --preset branchyard --input server=<branchyard-url> --input tenant=<tenant> --input audience=" + t.audience + "` and grant model scopes to that agent",
			branchyardGatewayStep,
		}
	}
	if t.tokenHelper {
		return []string{
			"ensure `aiplex` is on PATH and signed in (`aiplex auth print-token` must succeed) in the shell that runs `by`, so Branchyard's token-proxy helper can refresh tokens for access point " + t.accessPoint,
			branchyardGatewayStep,
		}
	}
	return branchyardRemaining(ref)
}

// branchyardRemaining is what is left to do by hand. ref is what [secrets]
// aiplex holds: the variable name, or "@path" for a file.
func branchyardRemaining(ref string) []string {
	if ref == "" { // an existing reference that is not printed
		return []string{
			"put the token in the variable or file that [secrets] aiplex names (its value is not shown here), in the shell that runs `by`: the output of `aiplex auth print-token`. The token expires: write it again to refresh",
			branchyardGatewayStep,
		}
	}
	token := "export " + ref + "=\"$(aiplex auth print-token)\"   # in the shell that runs `by`; Branchyard reads the variable named in [secrets]. The token expires: run it again to refresh (Branchyard reads the key when each turn's gateway starts)"
	if strings.HasPrefix(ref, "@") {
		token = "put the token in that file: " + strings.TrimPrefix(ref, "@") + "   # [secrets] aiplex names it. Write the output of `aiplex auth print-token` there; the token expires, so write it again to refresh"
	}
	return []string{
		token,
		branchyardGatewayStep,
	}
}

func branchyardNotes(t *byTables) []string {
	notes := append([]string{}, t.notWritten...)
	notes = append(notes,
		"`control_plane` is read only by a Branchyard that knows the AIPlex integration; an older one refuses this file when it reads it. Check with `by config validate`")
	if t.skillsOnly {
		notes = append(notes,
			"this access point exposes skills/MCP only (no models), so [models.backends."+tomlKey(t.skillsBackend)+"] and [skills] were configured without [[models.routes]]")
	} else {
		notes = append(notes,
			"every model the access point lists gets a route here. A call for any other model goes to the AIPlex backends of its API, or Branchyard refuses it; a plain backend in your file is sent only the models its own routes name (Branchyard's rule for calls no route matches)")
	}
	return notes
}

// BranchyardUserConfigPath returns Branchyard's user-level config file path
// ($BRANCHYARD_USER_CONFIG, or ~/.config/branchyard/config.toml).
func BranchyardUserConfigPath(home string) string {
	if custom := strings.TrimSpace(os.Getenv("BRANCHYARD_USER_CONFIG")); custom != "" {
		return custom
	}
	return filepath.Join(home, ".config", "branchyard", "config.toml")
}

// BranchyardFragment returns the tables to add to branchyard.toml, with the
// notes and remaining steps, without touching any file.
func BranchyardFragment(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	t, err := branchyardTables(c, o)
	if err != nil {
		return nil, err
	}
	return &Plan{Client: "branchyard", Print: t.text(), Notes: branchyardNotes(t), Remaining: branchyardRemainingFor(t, TokenEnv)}, nil
}

// PlanBranchyard plans the merge into branchyard.toml: ./branchyard.toml
// (project scope, which must exist), ~/.config/branchyard/config.toml (user
// scope, created when missing), or Options.File (created when missing).
func PlanBranchyard(c *aiplex.AccessPointConnect, o Options) (*Plan, error) {
	if o.Home == "" {
		return nil, fmt.Errorf("cannot find your home directory")
	}
	if o.scope() == "user" && o.File != "" {
		return nil, fmt.Errorf("--scope user and --file cannot be combined for branchyard; drop one")
	}
	t, err := branchyardTables(c, o)
	if err != nil {
		return nil, err
	}
	p := &Plan{Client: "branchyard", Notes: branchyardNotes(t), Remaining: branchyardRemainingFor(t, TokenEnv)}
	path := o.File
	createIfMissing := o.File != ""
	if path == "" {
		if o.scope() == "user" {
			path = BranchyardUserConfigPath(o.Home)
			createIfMissing = true
		} else {
			if o.Cwd == "" {
				return nil, fmt.Errorf("cannot find the working directory")
			}
			path = filepath.Join(o.Cwd, BranchyardFile)
		}
	} else if !filepath.IsAbs(path) && o.Cwd != "" {
		path = filepath.Join(o.Cwd, path)
	}
	data, existed, mode, err := readFile(path)
	if err != nil {
		return nil, err
	}
	if !existed && !createIfMissing {
		p.Print = t.text()
		p.Notes = append([]string{"no " + BranchyardFile + " in " + o.Cwd + ", so nothing was written (this may not be a Branchyard project): the tables above are what to add to your configuration, or pass --scope user (to write ~/.config/branchyard/config.toml for every repo) or --file PATH to create one"}, p.Notes...)
		return p, nil
	}
	m, err := mergeBranchyard(string(data), t)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !existed {
		mode = 0o644
	}
	p.Notes = append(p.Notes, m.notes...)
	p.Preamble = m.preamble
	p.Remaining = branchyardRemainingFor(t, m.shownRef)
	p.Changes = append(p.Changes, Change{Path: path, Before: data, Existed: existed, After: []byte(m.text), Mode: mode})
	p.Notes = append(p.Notes, "branchyard.toml is edited as text: tables AIPlex does not write keep their comments and order; entries are added or replaced in place and never removed, so remove a stale route by hand")
	return p, nil
}

// ---- merge --------------------------------------------------------------

type lineEdit struct {
	start, end int // replace lines[start:end]
	text       []string
}

// headerPath parses a table header line into its dotted path.
func headerPath(line string) (path []string, array, ok bool) {
	s := strings.TrimSpace(line)
	if !strings.HasPrefix(s, "[") {
		return nil, false, false
	}
	s = s[1:]
	if strings.HasPrefix(s, "[") {
		array, s = true, s[1:]
	}
	for {
		s = strings.TrimLeft(s, " \t")
		var part string
		switch {
		case s == "":
			return nil, false, false
		case s[0] == '"' || s[0] == '\'':
			q := s[0]
			i := 1
			for i < len(s) && s[i] != q {
				if q == '"' && s[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(s) {
				return nil, false, false
			}
			part, s = s[1:i], s[i+1:]
		default:
			i := 0
			for i < len(s) && (s[i] == '-' || s[i] == '_' || s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
				i++
			}
			if i == 0 {
				return nil, false, false
			}
			part, s = s[:i], s[i:]
		}
		path = append(path, part)
		s = strings.TrimLeft(s, " \t")
		switch {
		case strings.HasPrefix(s, "."):
			s = s[1:]
		case array && strings.HasPrefix(s, "]]"):
			return path, true, rest(s[2:])
		case !array && strings.HasPrefix(s, "]"):
			return path, false, rest(s[1:])
		default:
			return nil, false, false
		}
	}
}

func rest(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "#")
}

type header struct {
	line  int
	path  []string
	array bool
}

func headers(lines []string) []header {
	var out []header
	for i, l := range lines {
		if !tableHeader.MatchString(l) {
			continue
		}
		if p, arr, ok := headerPath(l); ok {
			out = append(out, header{i, p, arr})
		}
	}
	return out
}

// span is the lines of the table whose header is hs[k], without the blank and
// comment lines that precede the next header (they belong to it).
func span(lines []string, hs []header, k int) (start, end int) {
	start = hs[k].line
	end = len(lines)
	if k+1 < len(hs) {
		end = hs[k+1].line
	}
	for end > start+1 {
		t := strings.TrimSpace(lines[end-1])
		if t != "" && !strings.HasPrefix(t, "#") {
			break
		}
		end--
	}
	return start, end
}

func samePath(a, b []string) bool { return reflect.DeepEqual(a, b) }

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// globMatch mirrors glob_match in Branchyard's
// crates/branchyard-provision/src/connectors.rs, which route models are
// matched with: `*` matches any run of characters (dots included), `?` any one
// character, and everything else matches itself.
func globMatch(glob, text string) bool {
	g, t := glob, text
	gi, ti := 0, 0
	starG, starT := -1, 0
	for ti < len(t) {
		switch {
		case gi < len(g) && g[gi] == '*':
			starG, starT = gi, ti
			gi++
		case gi < len(g) && (g[gi] == t[ti] || g[gi] == '?'):
			gi++
			ti++
		case starG >= 0:
			gi = starG + 1
			starT++
			ti = starT
		default:
			return false
		}
	}
	return strings.Trim(g[gi:], "*") == ""
}

// anySpellingMatch mirrors Branchyard's any_spelling for routes naming
// control-plane (AIPlex) backends: case-insensitive and whitespace-trimmed.
func anySpellingMatch(pattern, model string) bool {
	lp := strings.ToLower(pattern)
	lm := strings.ToLower(model)
	return globMatch(lp, strings.TrimSpace(lm)) || globMatch(lp, lm) || globMatch(pattern, model)
}

func compatibleAIPlexAPI(a, b string) bool {
	if a == b {
		return true
	}
	return (a == byWireGenAI && b == byWireBusinessAICode) || (a == byWireBusinessAICode && b == byWireGenAI)
}

// merged is the result of a merge.
type merged struct {
	text      string
	notes     []string // after the write
	preamble  []string // before the diff: what the person should know to confirm it
	secretRef string   // what [secrets] aiplex holds: the variable name or "@path"; never printed as such
	shownRef  string   // secretRef when it may be printed, else ""
}

func quoteList(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = tomlString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// plainBackendNotes says what the AIPlex backends this command writes do to
// each plain backend (one without control_plane = "aiplex") of the user's file:
// Branchyard sends a plain backend only the model list unless a route names it,
// and cannot reach a generic one at all. The names come from the parsed file,
// the same parse the merge uses: backends written as [models.backends.NAME]
// tables come first in the file's order, then any other the parse knows (dotted
// keys, an inline table), sorted by name, since the text gives them no single
// place. A route names a backend in backends or fallbacks.
func plainBackendNotes(userBackends map[string]any, hs []header, userRoutes []any, isAIPlex func(string) bool) []string {
	var order []string
	seen := map[string]bool{}
	for _, h := range hs {
		if h.array || len(h.path) != 3 || h.path[0] != "models" || h.path[1] != "backends" {
			continue
		}
		if _, ok := userBackends[h.path[2]]; ok && !seen[h.path[2]] {
			seen[h.path[2]] = true
			order = append(order, h.path[2])
		}
	}
	var other []string
	for n := range userBackends {
		if !seen[n] {
			other = append(other, n)
		}
	}
	sort.Strings(other)
	order = append(order, other...)
	named := map[string]bool{}
	for _, ur := range userRoutes {
		r := asMap(ur)
		for _, n := range append(strs(r["backends"]), strs(r["fallbacks"])...) {
			named[n] = true
		}
	}
	var notes []string
	for _, n := range order {
		b := asMap(userBackends[n])
		if b == nil || isAIPlex(n) {
			continue
		}
		table := "[models.backends." + tomlKey(n) + "]"
		if api, _ := b["api"].(string); api == "generic" {
			notes = append(notes, fmt.Sprintf("your %s has api = \"generic\", which Branchyard cannot reach beside the AIPlex backends this command writes: its pass-through path is closed, and a route cannot name a generic backend for a model call", table))
			continue
		}
		if named[n] {
			continue
		}
		notes = append(notes, fmt.Sprintf("your %s is a plain backend that no [[models.routes]] names. Before, it took every call no route named; with an AIPlex backend in the file, Branchyard sends it only the model list. To keep it serving models, add a route that names it: a last [[models.routes]] with model = \"*\" and backends = [%s] sends it everything no earlier route names. This command does not write that route, because which models go to a provider directly is yours to decide", table, tomlString(n)))
	}
	return notes
}

// mergeBranchyard edits the file's text. What it can and cannot edit:
//   - tables in header form ([secrets], [models.backends.NAME],
//     [[models.routes]]) are found, replaced in place or inserted into;
//   - new tables are appended;
//   - dotted keys (models.backends.x.api = ...) are left alone and merged
//     around, as long as none of them defines an entry this command writes;
//   - an entry this command writes that exists only as dotted keys or an
//     inline table, or an inline `routes = [...]` array, cannot be extended:
//     the result would not parse and the command refuses.
//
// The result is parsed and compared with the original plus the intended
// entries, so no other change can get through.
func mergeBranchyard(before string, t *byTables) (*merged, error) {
	m, err := newByMerge(before, t)
	if err != nil {
		return nil, err
	}
	if err := m.refuseMixedRoutes(); err != nil {
		return nil, err
	}
	m.matchRoutes()
	for _, phase := range []func() error{m.mergeSecrets, m.mergeBackends, m.mergeTelemetry, m.mergeSkills} {
		if err := phase(); err != nil {
			return nil, err
		}
	}
	m.mergeRoutes()
	after := m.apply()
	if err := m.verify(after); err != nil {
		return nil, err
	}
	res := m.res
	sort.Strings(res.notes)
	// After the sort: these are in the file's order, not alphabetical.
	res.notes = append(res.notes, plainBackendNotes(m.userBackends, m.hs, m.userRoutes, m.isAIPlex)...)
	res.text = after
	return res, nil
}

// byMerge is the state of one mergeBranchyard: the parsed original, its
// lines and table headers, and the edits and appended tables collected by
// each phase.
type byMerge struct {
	before       string
	t            *byTables
	orig         map[string]any
	models       map[string]any
	userBackends map[string]any
	userRoutes   []any
	eol          string
	lines        []string
	hs           []header
	routeHeaders []int // index into hs of each [[models.routes]], in order

	edits           []lineEdit
	appended        []string
	res             *merged
	replaced        map[int]byRoute // user route index -> ours
	satisfied       map[int]bool    // index into t.routes
	writtenBackends map[string]byBackend
	wroteTelemetry  bool
	wroteSkills     bool
}

func newByMerge(before string, t *byTables) (*byMerge, error) {
	orig, err := parseTOML(before)
	if err != nil {
		return nil, fmt.Errorf("the existing file is not valid TOML (%v); fix it first, nothing was changed", err)
	}
	models := asMap(orig["models"])
	if orig["models"] != nil && models == nil {
		return nil, fmt.Errorf("`models` is not a table; fix it first, nothing was changed")
	}
	m := &byMerge{before: before, t: t, orig: orig, models: models, eol: "\n",
		res: &merged{secretRef: TokenEnv, shownRef: TokenEnv}, replaced: map[int]byRoute{}, satisfied: map[int]bool{},
		writtenBackends: map[string]byBackend{}}
	m.userBackends = asMap(models["backends"])
	m.userRoutes, _ = models["routes"].([]any)
	if i := strings.Index(before, "\n"); i > 0 && before[i-1] == '\r' {
		m.eol = "\r\n"
	}
	m.lines = strings.Split(before, "\n")
	m.hs = headers(m.lines)
	for k, h := range m.hs {
		if h.array && samePath(h.path, []string{"models", "routes"}) {
			m.routeHeaders = append(m.routeHeaders, k)
		}
	}
	return m, nil
}

// ins splits text into lines to insert, in the file's line ending.
func (m *byMerge) ins(text string) []string {
	l := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if m.eol == "\r\n" {
		for i := range l {
			l[i] += "\r"
		}
	}
	return l
}

func (m *byMerge) isAIPlex(name string) bool {
	if _, ours := m.t.backend(name); ours {
		return true
	}
	return asMap(m.userBackends[name])["control_plane"] == byControlPlane
}

func (m *byMerge) apiOf(name string) string {
	if b, ours := m.t.backend(name); ours {
		return b.api
	}
	s, _ := asMap(m.userBackends[name])["api"].(string)
	if s == "business_ai_code" {
		return byWireBusinessAICode
	}
	return s
}

func (m *byMerge) routeName(i int) string {
	what := fmt.Sprintf("models.routes[%d]", i)
	if i < len(m.routeHeaders) {
		what += fmt.Sprintf(" at line %d", m.hs[m.routeHeaders[i]].line+1)
	}
	return what
}

func namesOf(r map[string]any) []string {
	return append(strs(r["backends"]), strs(r["fallbacks"])...)
}

// headerIndex returns the index into hs of the last table header at path, or -1.
func (m *byMerge) headerIndex(path ...string) int {
	found := -1
	for k, h := range m.hs {
		if !h.array && samePath(h.path, path) {
			found = k
		}
	}
	return found
}

// refuseMixedRoutes refuses a user route that mixes AIPlex and plain
// backends, and a plain route that would take a model routed to AIPlex.
func (m *byMerge) refuseMixedRoutes() error {
	t := m.t
	for i, ur := range m.userRoutes {
		r := asMap(ur)
		model, _ := r["model"].(string)
		names := namesOf(r)
		var air, plain []string
		for _, n := range names {
			if m.isAIPlex(n) {
				air = append(air, n)
			} else {
				plain = append(plain, n)
			}
		}
		if len(air) > 0 && len(plain) > 0 {
			return fmt.Errorf("%s (model %q) names an AIPlex backend (%s) and a backend that is not one (%s). Branchyard refuses such a route, because an outage or a refusal of AIPlex would be bypassed by the direct provider. Remove or rename that route (or give the plain backend a route of its own), then run this again. Nothing was changed",
				m.routeName(i), model, strings.Join(air, ", "), strings.Join(plain, ", "))
		}
		if len(plain) > 0 {
			for _, ours := range t.routes {
				if globMatch(model, ours.model) {
					return fmt.Errorf("%s (model %q, backends = %s) names a backend that is not an AIPlex backend and matches %q, which this would route to AIPlex. A route that names an AIPlex backend may not be mixed with a plain one, and Branchyard takes the first route that matches, so this route would send %q straight to its provider; the new routes are added after it. Two ways forward: move that route below the new ones by hand, or run `aiplex connect %s --client branchyard` without --write and paste the printed tables above it. Nothing was changed",
						m.routeName(i), model, quoteList(strs(r["backends"])), ours.model, ours.model, t.accessPoint)
				}
			}
		}
	}
	return nil
}

// matchRoutes finds the new routes the file already satisfies, the user
// routes to replace in place, and the new routes an earlier route shadows.
func (m *byMerge) matchRoutes() {
	t := m.t
	for j, ours := range t.routes {
		for i, ur := range m.userRoutes {
			r := asMap(ur)
			if r["model"] != ours.model {
				continue
			}
			names := namesOf(r)
			includesOurs, same := false, len(names) > 0
			for _, n := range names {
				includesOurs = includesOurs || n == ours.backend
				same = same && m.isAIPlex(n) && compatibleAIPlexAPI(m.apiOf(n), ours.api)
			}
			// A route that names our backend is right whatever else it
			// carries (other AIPlex backends as failover, weights, a rate
			// limit, comments). A mix with a plain backend was refused above.
			if includesOurs {
				m.satisfied[j] = true
				break
			}
			if !same {
				continue
			}
			m.satisfied[j] = true
			{
				if _, done := m.replaced[i]; !done && i < len(m.routeHeaders) {
					m.replaced[i] = ours
					m.res.notes = append(m.res.notes, fmt.Sprintf("replaced your %s (model %q) with the AIPlex route; see the diff", m.routeName(i), ours.model))
				}
			}
			break
		}
	}
	// A new route that an earlier AIPlex route already takes the model for is
	// never used. That cannot bypass AIPlex, so it is a note, not a refusal.
	for j, ours := range t.routes {
		if m.satisfied[j] {
			continue
		}
		for i, ur := range m.userRoutes {
			r := asMap(ur)
			if _, gone := m.replaced[i]; gone {
				continue
			}
			pattern, _ := r["model"].(string)
			routeIsAIPlex := false
			for _, n := range namesOf(r) {
				if m.isAIPlex(n) {
					routeIsAIPlex = true
					break
				}
			}
			matched := false
			if routeIsAIPlex {
				matched = anySpellingMatch(pattern, ours.model)
			} else {
				matched = globMatch(pattern, ours.model)
			}
			if !matched {
				continue
			}
			applies := r["backend_model"] != nil
			for _, n := range namesOf(r) {
				bAPI := m.apiOf(n)
				applies = applies || bAPI == ours.api || (ours.api == byWireGenAI && bAPI == byWireBusinessAICode && m.isAIPlex(n))
			}
			if applies {
				m.res.notes = append(m.res.notes, fmt.Sprintf("the new route for %q (to %s) will not take effect: your %s (model %q) comes first and matches it; move the new route above it", ours.model, ours.backend, m.routeName(i), r["model"]))
				break
			}
		}
	}
}

// mergeSecrets adds the [secrets] reference when a backend needs one, and
// keeps a reference the file already has.
func (m *byMerge) mergeSecrets() error {
	t := m.t
	// [secrets] (omitted when tokenHelper or turnToken is enabled)
	if t.needsSecret() {
		secrets := asMap(m.orig["secrets"])
		if m.orig["secrets"] != nil && secrets == nil {
			return fmt.Errorf("`secrets` is not a table; fix it first, nothing was changed")
		}
		secretsHeader := m.headerIndex("secrets")
		cur, has := secrets[bySecretName]
		switch {
		case has:
			ref, _ := cur.(string)
			if !validSecretRef(ref) {
				// The value is never printed: it may be a token pasted by mistake.
				return fmt.Errorf("[secrets] %s holds neither a variable name nor an @path, which is all Branchyard reads there. If it is a token, remove it from the file now (it is stored in clear) and replace it with the name of a variable or an @path to a file that holds it. Nothing was changed", bySecretName)
			}
			// The person's own reference stays exactly as it is.
			m.res.secretRef = ref
			if safeToPrintRef(ref) {
				m.res.shownRef = ref
				if ref != TokenEnv {
					m.res.preamble = append(m.res.preamble, fmt.Sprintf("your [secrets] already has %s = %s; it is kept as it is and the AIPlex backends use it, so it must name where your AIPlex token is", bySecretName, tomlString(ref)))
				}
			} else {
				m.res.preamble = append(m.res.preamble, "your [secrets] already has an aiplex entry; it is kept as it is and the AIPlex backends use it (its value is not shown, because a value shaped like a variable name could be a token pasted by mistake)")
			}
		case secretsHeader >= 0:
			m.edits = append(m.edits, lineEdit{m.hs[secretsHeader].line + 1, m.hs[secretsHeader].line + 1, m.ins(bySecretName + " = " + tomlString(TokenEnv))})
		case m.orig["secrets"] != nil:
			return fmt.Errorf("`secrets` is defined in a form this command cannot extend (an inline table or dotted keys); write it as a [secrets] table, nothing was changed")
		default:
			m.appended = append(m.appended, bySecretsText)
		}
	}
	return nil
}

// mergeBackends replaces or appends each AIPlex backend unless the file
// already has it exactly as it would be written.
func (m *byMerge) mergeBackends() error {
	for _, b := range m.t.backends {
		cur, has := m.userBackends[b.name]
		if user := asMap(cur); has && user != nil {
			adoptTokenHelper(&b, user)
			if backendAsWritten(b, user) { // already as it would be written: keep it, comments and extra keys too
				continue
			}
		}
		m.writtenBackends[b.name] = b
		if err := m.writeBackend(b, has); err != nil {
			return err
		}
	}
	return nil
}

// adoptTokenHelper keeps a valid token proxy context and binary the user
// already set for the same access point.
func adoptTokenHelper(b *byBackend, user map[string]any) {
	if !b.tokenHelper {
		return
	}
	tp := asMap(user["token_proxy"])
	if tp == nil || tp["access_point"] != b.accessPoint {
		return
	}
	if b.helperContext == "" {
		if ctx, ok := tp["context"].(string); ok && validTokenProxyContext(ctx) {
			b.helperContext = ctx
		}
	}
	if b.helperBinary == "" {
		if bin, ok := tp["binary"].(string); ok && validTokenProxyBinary(bin) {
			b.helperBinary = bin
		}
	}
}

// backendAsWritten reports whether the user's backend table already holds
// exactly what this command would write, and no key that would override it.
func backendAsWritten(b byBackend, user map[string]any) bool {
	for k, v := range b.fields() {
		if !reflect.DeepEqual(user[k], v) {
			return false
		}
	}
	_, hasKeyCmd := user["key_command"]
	_, hasAudience := user["audience"]
	compat, compatStr := user["compat"].(string)
	compatOK := user["compat"] == nil || (compatStr && (compat == "" || compat == "none"))
	if hasKeyCmd || !compatOK {
		return false
	}
	_, hasKey := user["key"]
	_, hasTP := user["token_proxy"]
	_, hasAuth := user["auth"]
	switch {
	case b.turnToken:
		return !hasKey && !hasTP
	case b.tokenHelper:
		return !hasKey && !hasAudience
	default:
		return !hasAuth && !hasTP && !hasAudience
	}
}

// writeBackend replaces the user's [models.backends.<name>] table and its
// sub-tables, or appends the backend when the file has none.
func (m *byMerge) writeBackend(b byBackend, has bool) error {
	path := []string{"models", "backends", b.name}
	hk := -1
	var subHeaders []int
	for k, h := range m.hs {
		if !h.array && samePath(h.path, path) {
			hk = k
		} else if len(h.path) > 3 && samePath(h.path[:3], path) {
			subHeaders = append(subHeaders, k)
		}
	}
	// The table to replace is the backend's own header, or else its first sub-table.
	replace, drop := hk, subHeaders
	if hk < 0 && len(subHeaders) > 0 {
		replace, drop = subHeaders[0], subHeaders[1:]
	}
	switch {
	case has && replace >= 0:
		start, end := span(m.lines, m.hs, replace)
		m.edits = append(m.edits, lineEdit{start, end, m.ins(b.text())})
		for _, subK := range drop {
			subStart, subEnd := span(m.lines, m.hs, subK)
			m.edits = append(m.edits, lineEdit{subStart, subEnd, nil})
		}
		m.res.notes = append(m.res.notes, fmt.Sprintf("replaced your [models.backends.%s] with the AIPlex values; see the diff", b.name))
	case has:
		return fmt.Errorf("backend %q is defined in a form this command cannot edit (an inline table or dotted keys); write it as a [models.backends.%s] table or remove it, nothing was changed", b.name, b.name)
	default:
		m.appended = append(m.appended, b.text())
	}
	return nil
}

// mergeTelemetry writes [models.telemetry] when --with-telemetry aiplex is enabled.
func (m *byMerge) mergeTelemetry() error {
	t := m.t
	// [models.telemetry] (when --with-telemetry aiplex is enabled)
	if t.telemetryBackend != "" {
		curTel, hasTel := m.models["telemetry"]
		userTelemetry := asMap(curTel)
		if hasTel && userTelemetry == nil {
			return fmt.Errorf("`models.telemetry` is not a table; fix it first, nothing was changed")
		}
		telRight := false
		if hasTel && userTelemetry != nil {
			telRight = userTelemetry["endpoint"] == nil
			for k, v := range t.telemetryFields() {
				telRight = telRight && reflect.DeepEqual(userTelemetry[k], v)
			}
		}
		if !telRight {
			m.wroteTelemetry = true
			thk := m.headerIndex("models", "telemetry")
			switch {
			case hasTel && thk >= 0:
				start, end := span(m.lines, m.hs, thk)
				m.edits = append(m.edits, lineEdit{start, end, m.ins(t.telemetryText())})
				m.res.notes = append(m.res.notes, "replaced your [models.telemetry] with the AIPlex values; see the diff")
			case hasTel:
				return fmt.Errorf("`models.telemetry` is defined in a form this command cannot edit (an inline table or dotted keys); write it as a [models.telemetry] table or remove it, nothing was changed")
			default:
				m.appended = append(m.appended, t.telemetryText())
			}
		}
	}
	return nil
}

// mergeSkills writes the [skills] backend when --with-skills is enabled.
func (m *byMerge) mergeSkills() error {
	t := m.t
	// [skills] (when --with-skills is enabled)
	if t.skillsBackend != "" {
		userSkills := asMap(m.orig["skills"])
		if m.orig["skills"] != nil && userSkills == nil {
			return fmt.Errorf("`skills` is not a table; fix it first, nothing was changed")
		}
		curBackend, hasSkillsBackend := userSkills["backend"]
		if !hasSkillsBackend || curBackend != t.skillsBackend {
			m.wroteSkills = true
			shk := m.headerIndex("skills")
			switch {
			case !hasSkillsBackend && shk >= 0:
				m.edits = append(m.edits, lineEdit{m.hs[shk].line + 1, m.hs[shk].line + 1, m.ins("backend = " + tomlString(t.skillsBackend))})
			case hasSkillsBackend && shk >= 0:
				start, end := span(m.lines, m.hs, shk)
				replacedLine := false
				for ln := start + 1; ln < end; ln++ {
					trimmed := strings.TrimSpace(m.lines[ln])
					if strings.HasPrefix(trimmed, "backend") && strings.Contains(trimmed, "=") {
						m.edits = append(m.edits, lineEdit{ln, ln + 1, m.ins("backend = " + tomlString(t.skillsBackend))})
						replacedLine = true
						m.res.notes = append(m.res.notes, fmt.Sprintf("updated [skills] backend to %q; see the diff", t.skillsBackend))
						break
					}
				}
				if !replacedLine {
					return fmt.Errorf("`skills.backend` is defined in a form this command cannot edit; set it under [skills], nothing was changed")
				}
			case m.orig["skills"] != nil:
				return fmt.Errorf("`skills` is defined in a form this command cannot extend (an inline table or dotted keys); write it as a [skills] table, nothing was changed")
			default:
				m.appended = append(m.appended, t.skillsText())
			}
		}
	}
	return nil
}

// mergeRoutes replaces the matched user routes and appends the new ones.
func (m *byMerge) mergeRoutes() {
	t := m.t
	// routes
	for i, ours := range m.replaced {
		start, end := span(m.lines, m.hs, m.routeHeaders[i])
		m.edits = append(m.edits, lineEdit{start, end, m.ins(ours.text())})
	}
	for j, r := range t.routes {
		if !m.satisfied[j] {
			m.appended = append(m.appended, r.text())
		}
	}
}

// apply applies the edits and appends the new tables, returning the text.
func (m *byMerge) apply() string {
	// Apply from the bottom up. At the same line a replacement goes before an
	// insertion, so the inserted line ends up above the replaced table.
	sort.SliceStable(m.edits, func(a, b int) bool {
		if m.edits[a].start != m.edits[b].start {
			return m.edits[a].start > m.edits[b].start
		}
		return m.edits[a].end > m.edits[a].start && m.edits[b].end == m.edits[b].start
	})
	for _, e := range m.edits {
		if e.end == len(m.lines) && len(e.text) > 0 && m.eol == "\r\n" {
			// The file has no final newline: do not give the last line a lone CR.
			e.text = append([]string{}, e.text...)
			e.text[len(e.text)-1] = strings.TrimSuffix(e.text[len(e.text)-1], "\r")
		}
		m.lines = append(m.lines[:e.start:e.start], append(append([]string{}, e.text...), m.lines[e.end:]...)...)
	}
	after := strings.Join(m.lines, "\n")
	if len(m.appended) > 0 {
		if after != "" && !strings.HasSuffix(after, "\n") {
			after += m.eol
		}
		if strings.TrimSpace(after) != "" {
			after += m.eol
		}
		after += strings.ReplaceAll(strings.Join(m.appended, "\n"), "\n", m.eol)
	}
	return after
}

// verify parses the result and compares it with the original plus the
// intended entries, so no other change can get through.
func (m *byMerge) verify(after string) error {
	t := m.t
	got, err := parseTOML(after)
	if err != nil {
		return fmt.Errorf("the merged file would not be valid TOML (%v). It probably defines [models], its backends or its routes in a form this command cannot extend (an inline table, dotted keys that define an entry written here, or an inline `routes = [...]` array); write them as tables or add the tables by hand (`aiplex connect <access-point> --client branchyard` prints them). Nothing was changed", err)
	}
	want, _ := parseTOML(m.before)
	if t.needsSecret() {
		ws := asMap(want["secrets"])
		if ws == nil {
			ws = map[string]any{}
			want["secrets"] = ws
		}
		ws[bySecretName] = m.res.secretRef
	}
	wm := asMap(want["models"])
	if wm == nil {
		wm = map[string]any{}
		want["models"] = wm
	}
	wb := asMap(wm["backends"])
	if wb == nil {
		wb = map[string]any{}
		wm["backends"] = wb
	}
	for _, b := range t.backends {
		if wbSpec, wrote := m.writtenBackends[b.name]; wrote {
			wb[b.name] = wbSpec.fields()
		}
	}
	if m.wroteTelemetry {
		wm["telemetry"] = t.telemetryFields()
	}
	if m.wroteSkills {
		wsk := asMap(want["skills"])
		if wsk == nil {
			wsk = map[string]any{}
			want["skills"] = wsk
		}
		wsk["backend"] = t.skillsBackend
	}
	wr, _ := wm["routes"].([]any)
	for i, ours := range m.replaced {
		wr[i] = ours.fields()
	}
	for j, r := range t.routes {
		if !m.satisfied[j] {
			wr = append(wr, r.fields())
		}
	}
	if wr != nil {
		wm["routes"] = wr
	}
	if !reflect.DeepEqual(want, got) {
		return fmt.Errorf("refusing to write: the merge would change settings other than the AIPlex tables (the file probably has a layout this command cannot edit safely); add the tables by hand. Nothing was changed")
	}
	return nil
}
