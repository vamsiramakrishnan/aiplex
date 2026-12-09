package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const byPlanted = "tok-PLANTED-branchyard-0123456789"

// byStub is an access point `local` with an Anthropic and an OpenAI model. The
// planted token sits where a token could plausibly leak from a response.
func byStub(t *testing.T) (url string, requests *atomic.Int64) {
	t.Helper()
	requests = &atomic.Int64{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"local","client":"generic","base_urls":{"anthropic":"https://aiplex.example.com/ap/local","openai":"https://aiplex.example.com/ap/local/v1"},
"models":[{"name":"mock-claude","protocols":["anthropic-messages"]},{"name":"mock-gpt","protocols":["openai-chat-completions"]},{"name":"mock-responses","protocols":["openai-responses"]}],
"endpoints":[],"auth":{"scheme":"bearer","header":"Authorization: Bearer ` + byPlanted + `","token_env":"AIPLEX_TOKEN","steps":["export AIPLEX_TOKEN=` + byPlanted + `"]},
"snippets":[{"title":"x","body":"` + byPlanted + `"}],"notes":["` + byPlanted + `"]}`))
	}))
	t.Cleanup(ts.Close)
	return ts.URL, requests
}

func byEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_TOKEN", byPlanted)
	return home
}

// Item 12: the print path.
func TestConnectBranchyardPrintsTheTables(t *testing.T) {
	byEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard")
	if err != nil {
		t.Fatalf("%v\n%s", err, errs)
	}
	for _, want := range []string{
		"[secrets]\naiplex = \"AIPLEX_TOKEN\"\n",
		"[models.backends.aiplex-local-anthropic]\napi = \"anthropic\"\nurl = \"https://aiplex.example.com/ap/local\"\nkey = \"aiplex\"\ncontrol_plane = \"aiplex\"\n",
		"[models.backends.aiplex-local-openai]\napi = \"openai\"\nurl = \"https://aiplex.example.com/ap/local\"\nkey = \"aiplex\"\ncontrol_plane = \"aiplex\"\n",
		"[[models.routes]]\nmodel = \"mock-claude\"\nbackends = [\"aiplex-local-anthropic\"]\n",
		"[[models.routes]]\nmodel = \"mock-gpt\"\nbackends = [\"aiplex-local-openai\"]\n",
		"[[models.routes]]\nmodel = \"mock-responses\"\nbackends = [\"aiplex-local-openai\"]\n",
		`export AIPLEX_TOKEN="$(aiplex auth print-token)"`,
		"branchyard.toml",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, byPlanted) || strings.Contains(errs, byPlanted) {
		t.Errorf("the token is in the output:\n%s", out)
	}
	// Item 10: the hint names the file and what --write does to it.
	if !strings.Contains(out, "aiplex connect local --client branchyard --write") || strings.Contains(out, "client's own config") {
		t.Errorf("hint:\n%s", out)
	}
}

// Item 9: flags this client refuses are usage errors, before any request.
func TestConnectBranchyardRefusedFlagsAreUsageErrorsBeforeTheServer(t *testing.T) {
	home := byEnv(t)
	url, requests := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	yard := filepath.Join(home, "branchyard.toml")
	os.WriteFile(yard, []byte("# yard\n"), 0o600)
	for _, flags := range [][]string{{"--model", "m"}, {"--scope", "user"}, {"--with-telemetry", "http://localhost:4318"}, {"--with-telemetry", "aiplex", "--telemetry-protocol", "grpc"}} {
		args := append([]string{"connect", "local", "--client", "branchyard", "--write", "--dry-run", "--file", yard}, flags...)
		_, _, err := runCLI(t, args...)
		if err == nil || exitCodeOf(err) != 2 {
			t.Errorf("%v: want exit 2, got %v (code %d)", flags, err, exitCodeOf(err))
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d request(s) reached the server before the flags were refused", n)
	}
}

func TestConnectBranchyardTokenHelperAndTelemetryWrite(t *testing.T) {
	home := byEnv(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"staging","client":"generic","base_urls":{"genai":"https://aiplex.example.com/ap/staging","businessaicode":"https://aiplex.example.com/ap/staging/v1"},
"models":[{"name":"gemini-2.5-pro","protocols":["google-genai","google-businessaicode"]},{"name":"baic-only","protocols":["google-businessaicode"]}],
"endpoints":[],"auth":{"scheme":"bearer","header":"Authorization: Bearer $AIPLEX_TOKEN","token_env":"AIPLEX_TOKEN","steps":[]},"snippets":[],"notes":[]}`))
	}))
	defer ts.Close()
	t.Setenv("AIPLEX_URL", ts.URL)

	yard := filepath.Join(home, "branchyard.toml")
	out, errs, err := runCLI(t, "connect", "staging", "--client", "branchyard", "--write", "--yes", "--token-helper", "--with-telemetry", "aiplex", "--file", yard)
	if err != nil {
		t.Fatalf("connect branchyard --write --token-helper --with-telemetry aiplex: %v\n%s", err, errs)
	}
	// Diff must display access_point = "staging" and auth = "token-proxy" unredacted!
	for _, want := range []string{`auth = "token-proxy"`, `token_proxy = { access_point = "staging" }`, `[models.telemetry]`, `backend = "aiplex-staging-genai"`} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout diff missing %q:\n%s", want, out)
		}
	}
	raw, err := os.ReadFile(yard)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "[secrets]") || strings.Contains(got, `key = "aiplex"`) {
		t.Errorf("--token-helper must omit [secrets] and key = \"aiplex\":\n%s", got)
	}
	for _, want := range []string{
		"[models.backends.aiplex-staging-genai]\napi = \"genai\"\nurl = \"https://aiplex.example.com/ap/staging\"\nauth = \"token-proxy\"\ntoken_proxy = { access_point = \"staging\" }\ncontrol_plane = \"aiplex\"\n",
		"[models.backends.aiplex-staging-google-businessaicode]\napi = \"google-businessaicode\"\nurl = \"https://aiplex.example.com/ap/staging\"\nauth = \"token-proxy\"\ntoken_proxy = { access_point = \"staging\" }\ncontrol_plane = \"aiplex\"\n",
		"[models.telemetry]\nbackend = \"aiplex-staging-genai\"\nprotocol = \"http/protobuf\"\n",
		"model = \"gemini-2.5-pro\"\nbackends = [\"aiplex-staging-genai\"]",
		"model = \"baic-only\"\nbackends = [\"aiplex-staging-google-businessaicode\"]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("written branchyard.toml missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, `model = "gemini-2.5-pro"`) != 1 {
		t.Errorf("expected single deduplicated route for gemini-2.5-pro:\n%s", got)
	}

	// Second run is idempotent.
	out2, errs2, err2 := runCLI(t, "connect", "staging", "--client", "branchyard", "--write", "--yes", "--token-helper", "--with-telemetry", "aiplex", "--file", yard)
	if err2 != nil || !strings.Contains(out2, "already up to date") {
		t.Fatalf("expected idempotent second run, got err=%v out=%s errs=%s", err2, out2, errs2)
	}
}

// Item 2 at the command: the note about an existing reference comes before the
// diff, and the diff does not hide it.
func TestConnectBranchyardNamesAnExistingSecretReferenceBeforeTheDiff(t *testing.T) {
	home := byEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	yard := filepath.Join(home, "branchyard.toml")
	os.WriteFile(yard, []byte("[secrets]\naiplex = \"@/run/secrets/aiplex\"\n"), 0o600)
	out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--write", "--dry-run", "--file", yard)
	if err != nil {
		t.Fatalf("%v\n%s", err, errs)
	}
	note, diff := strings.Index(out, "@/run/secrets/aiplex"), strings.Index(out, "--- a/")
	if note < 0 || diff < 0 || note > diff {
		t.Errorf("the note must name the reference before the diff:\n%s", out)
	}
	if strings.Contains(out, "AIPLEX_TOKEN\"") && !strings.Contains(out, "put the token in that file") {
		t.Errorf("remaining step:\n%s", out)
	}
}

// Round 2 item 1: an existing [secrets] aiplex value is printed only when it is
// a reference that cannot be a pasted token.
func TestConnectBranchyardNeverPrintsAnUnsafeSecretValue(t *testing.T) {
	home := byEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	yard := filepath.Join(home, "branchyard.toml")
	type tc struct {
		name, line, value string
		refuse            bool
	}
	for _, c := range []tc{
		{"hyphenated token", `aiplex = "sk-live-abc123def456ghi789"`, "sk-live-abc123def456ghi789", true},
		{"token shaped like a name", `aiplex = "sk_live_abc123def456ghi789"`, "sk_live_abc123def456ghi789", false},
		{"shell text", `aiplex = "A; rm -rf ~"`, "rm -rf", true},
		{"empty", `aiplex = ""`, "", true},
		{"multi-line", "aiplex = \"\"\"\nline-one-secret\nline-two\"\"\"", "line-one-secret", true},
		{"bare @", `aiplex = "@"`, "", true},
		{"path", `aiplex = "@/run/secrets/aiplex"`, "", false},
		{"conventional name", `aiplex = "MY_AIPLEX_TOKEN"`, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := "[secrets]\n" + c.line + "\n"
			os.WriteFile(yard, []byte(file), 0o600)
			out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--write", "--dry-run", "--file", yard)
			all := out + "\n" + errs
			if c.value != "" && strings.Contains(all, c.value) {
				t.Errorf("the value is printed:\n%s", all)
			}
			if c.refuse {
				if err == nil || exitCodeOf(err) == 0 {
					t.Errorf("must be refused:\n%s", all)
				}
				if !strings.Contains(all, "neither a variable name nor an @path") {
					t.Errorf("message:\n%s", all)
				}
			} else if err != nil {
				t.Fatalf("%v\n%s", err, all)
			}
			if b, _ := os.ReadFile(yard); string(b) != file {
				t.Errorf("file changed:\n%s", b)
			}
			if c.name == "token shaped like a name" && !strings.Contains(all, "not shown") {
				t.Errorf("a hidden reference must say so:\n%s", all)
			}
			if c.name == "conventional name" && !strings.Contains(all, `export MY_AIPLEX_TOKEN=`) {
				t.Errorf("a conventional name may be printed:\n%s", all)
			}
		})
	}
}

func TestConnectBranchyardJSONAndGeminiCLIPassthrough(t *testing.T) {
	byEnv(t)
	var seenClient string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenClient = r.URL.Query().Get("client")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"local","client":"` + seenClient + `","base_urls":{"anthropic":"https://aiplex.example.com/ap/local","openai":"https://aiplex.example.com/ap/local/v1","genai":"https://aiplex.example.com/ap/local"},
"models":[{"name":"mock-claude","protocols":["anthropic-messages"]},{"name":"mock-gpt","protocols":["openai-chat-completions"]},{"name":"mock-gemini","protocols":["google-genai"]}],
"endpoints":[],"auth":{"scheme":"bearer","header":"Authorization: Bearer $AIPLEX_TOKEN","token_env":"AIPLEX_TOKEN","steps":[]},
"snippets":[{"title":"Gemini CLI: ~/.gemini/settings.json (merge)","language":"json","content":"{\"mcpServers\":{}}"}],"notes":[]}`))
	}))
	defer ts.Close()
	t.Setenv("AIPLEX_URL", ts.URL)

	// branchyard -o json must include the Branchyard TOML snippet and request client=branchyard.
	out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "-o", "json")
	if err != nil {
		t.Fatalf("branchyard -o json: %v\n%s", err, errs)
	}
	if seenClient != "branchyard" {
		t.Fatalf("expected API query client=branchyard, got %q", seenClient)
	}
	for _, want := range []string{`"client": "branchyard"`, `"language": "toml"`, `aiplex-local-anthropic`, `control_plane = \"aiplex\"`} {
		if !strings.Contains(out, want) {
			t.Errorf("branchyard -o json missing %q:\n%s", want, out)
		}
	}

	// gemini-cli must request client=gemini-cli (not generic) and preserve ClientPlex snippets.
	out, errs, err = runCLI(t, "connect", "local", "--client", "gemini-cli")
	if err != nil {
		t.Fatalf("gemini-cli: %v\n%s", err, errs)
	}
	if seenClient != "gemini-cli" {
		t.Fatalf("expected API query client=gemini-cli, got %q", seenClient)
	}
	if !strings.Contains(out, "Gemini CLI: ~/.gemini/settings.json") {
		t.Errorf("gemini-cli output missing ClientPlex snippet:\n%s", out)
	}
}

func TestConnectSEP2640SkillsOnlyWrite(t *testing.T) {
	home := byEnv(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_point_id":"skills-only","client":"generic","base_urls":{},"models":[],"endpoints":[],
"mcp_url":"https://aiplex.example.com/ap/skills-only/mcp",
"skills_url":"https://aiplex.example.com/ap/skills-only/skills",
"auth":{"scheme":"bearer","header":"Authorization: Bearer $AIPLEX_TOKEN","token_env":"AIPLEX_TOKEN","steps":[]},"snippets":[],"notes":[]}`))
	}))
	defer ts.Close()
	t.Setenv("AIPLEX_URL", ts.URL)

	// 1. Claude Code: configures MCP + OTLP derived from MCPURL/SkillsURL without touching model settings.
	out, errs, err := runCLI(t, "connect", "skills-only", "--client", "claude-code", "--write", "--yes", "--with-telemetry", "aiplex")
	if err != nil {
		t.Fatalf("claude-code skills-only write failed: %v\n%s", err, errs)
	}
	if strings.Contains(out+errs, byPlanted) {
		t.Fatalf("claude-code output leaked token")
	}
	claudeMCP, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatalf("read .claude.json: %v", err)
	}
	if !strings.Contains(string(claudeMCP), "https://aiplex.example.com/ap/skills-only/mcp") {
		t.Fatalf(".claude.json missing SEP-2640 mcp_url:\n%s", string(claudeMCP))
	}
	claudeSettings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("read .claude/settings.json: %v", err)
	}
	if strings.Contains(string(claudeSettings), "ANTHROPIC_BASE_URL") {
		t.Fatalf("skills-only AP must not set ANTHROPIC_BASE_URL:\n%s", string(claudeSettings))
	}
	if !strings.Contains(string(claudeSettings), "https://aiplex.example.com/otlp") {
		t.Fatalf("skills-only AP --with-telemetry aiplex did not derive OTLP URL:\n%s", string(claudeSettings))
	}

	// 2. Codex: configures [mcp_servers] + [otel] without writing [model_providers.aiplex].
	out, errs, err = runCLI(t, "connect", "skills-only", "--client", "codex", "--write", "--yes", "--with-telemetry", "aiplex")
	if err != nil {
		t.Fatalf("codex skills-only write failed: %v\n%s", err, errs)
	}
	if strings.Contains(out+errs, byPlanted) {
		t.Fatalf("codex output leaked token")
	}
	codexCfg, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatalf("read .codex/config.toml: %v", err)
	}
	if !strings.Contains(string(codexCfg), "https://aiplex.example.com/ap/skills-only/mcp") || !strings.Contains(string(codexCfg), "https://aiplex.example.com/otlp/v1/logs") {
		t.Fatalf("codex config missing MCP or OTLP:\n%s", string(codexCfg))
	}
	if strings.Contains(string(codexCfg), "[model_providers.aiplex]") {
		t.Fatalf("codex skills-only AP must not write model provider:\n%s", string(codexCfg))
	}

	// 3. Branchyard: configures skills-only backend + [skills] with no [[models.routes]], and is idempotent.
	yard := filepath.Join(home, "branchyard.toml")
	out, errs, err = runCLI(t, "connect", "skills-only", "--client", "branchyard", "--write", "--yes", "--with-telemetry", "aiplex", "--file", yard)
	if err != nil {
		t.Fatalf("branchyard skills-only write failed: %v\n%s", err, errs)
	}
	if strings.Contains(out+errs, byPlanted) {
		t.Fatalf("branchyard output leaked token")
	}
	yardRaw, err := os.ReadFile(yard)
	if err != nil {
		t.Fatalf("read branchyard.toml: %v", err)
	}
	got := string(yardRaw)
	for _, want := range []string{
		"[models.backends.aiplex-skills-only-skills]",
		`url = "https://aiplex.example.com/ap/skills-only"`,
		`control_plane = "aiplex"`,
		"[skills]\nbackend = \"aiplex-skills-only-skills\"",
		"[models.telemetry]\nbackend = \"aiplex-skills-only-skills\"",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("branchyard.toml missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "[[models.routes]]") {
		t.Fatalf("branchyard skills-only AP must not emit model routes:\n%s", got)
	}
	out2, errs2, err2 := runCLI(t, "connect", "skills-only", "--client", "branchyard", "--write", "--yes", "--with-telemetry", "aiplex", "--file", yard)
	if err2 != nil || !strings.Contains(out2, "already up to date") {
		t.Fatalf("expected idempotent second run, got err=%v out=%s errs=%s", err2, out2, errs2)
	}
}
