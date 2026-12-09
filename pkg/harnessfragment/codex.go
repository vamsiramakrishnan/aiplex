package harnessfragment

import (
	"fmt"
	"strings"
)

// TOMLFragment separates top-level values from tables so a writer can preserve
// existing comments and keys. Ownership is part of the rendered fragment;
// printing and merging must not independently guess which paths it controls.
type TOMLFragment struct {
	Top         string
	Tables      string
	OwnedTop    []string
	OwnedTables [][]string
}

func (f TOMLFragment) String() string { return f.Top + "\n" + f.Tables }

type CodexTokenHelper struct {
	Command           string
	Args              []string
	TimeoutMS         int
	RefreshIntervalMS int
}

// CodexGateway is the shared Responses-provider configuration. The caller owns
// endpoint/model selection and credential references; rendering never resolves a
// credential or executes a helper. Print-only plans may disable web search; the
// workstation writer leaves that existing user preference outside its ownership.
type CodexGateway struct {
	Model, Name, BaseURL, CredentialEnv string
	Helper                              *CodexTokenHelper
	DisableWebSearch                    bool
}

func RenderCodexGateway(c CodexGateway) (TOMLFragment, error) {
	if c.BaseURL == "" || (c.Helper == nil) == (c.CredentialEnv == "") {
		return TOMLFragment{}, fmt.Errorf("Codex gateway needs an endpoint and exactly one credential source")
	}
	if c.Name == "" {
		c.Name = "AIPlex gateway"
	}
	var top, tables strings.Builder
	ownedTop := []string{"model_provider"}
	_, _ = fmt.Fprintf(&top, "model_provider = \"aiplex\"\n")
	if c.Model != "" {
		_, _ = fmt.Fprintf(&top, "model = %s\n", TOMLString(c.Model))
		ownedTop = append(ownedTop, "model")
	}
	if c.DisableWebSearch {
		top.WriteString("web_search = \"disabled\"\n")
		ownedTop = append(ownedTop, "web_search")
	}
	_, _ = fmt.Fprintf(&tables, "[model_providers.aiplex]\nname = %s\nbase_url = %s\nwire_api = \"responses\"\n", TOMLString(c.Name), TOMLString(c.BaseURL))
	if c.Helper == nil {
		_, _ = fmt.Fprintf(&tables, "requires_openai_auth = false\nenv_key = %s\n", TOMLString(c.CredentialEnv))
	} else {
		h := c.Helper
		if h.Command == "" || h.TimeoutMS < 0 || h.RefreshIntervalMS < 0 {
			return TOMLFragment{}, fmt.Errorf("Codex helper needs a command and nonnegative timing")
		}
		args := make([]string, len(h.Args))
		for i, arg := range h.Args {
			args[i] = TOMLString(arg)
		}
		timeout := h.TimeoutMS
		if timeout == 0 {
			timeout = 5000
		}
		_, _ = fmt.Fprintf(&tables, "\n[model_providers.aiplex.auth]\ncommand = %s\nargs = [%s]\ntimeout_ms = %d\nrefresh_interval_ms = %d\n", TOMLString(h.Command), strings.Join(args, ", "), timeout, h.RefreshIntervalMS)
	}
	return TOMLFragment{Top: top.String(), Tables: tables.String(), OwnedTop: ownedTop, OwnedTables: [][]string{{"model_providers", "aiplex"}}}, nil
}

// TOMLString quotes a TOML basic string without JSON's unsupported escapes.
func TOMLString(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			sb.WriteString(`\"`)
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '\n':
			sb.WriteString(`\n`)
		case r == '\t':
			sb.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			_, _ = fmt.Fprintf(&sb, `\u%04X`, r)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}
