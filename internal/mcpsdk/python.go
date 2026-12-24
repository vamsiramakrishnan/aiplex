package mcpsdk

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

// Only ASCII letters, digits, underscores, dots and hyphens reach this point.
// Escape *every* colliding name so adding a new server cannot redirect an
// existing spelling to a different connector. _mcp_ is a reserved namespace.
func aliases(names []string) map[string]string {
	const reserved = " False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield call execute "
	normalized := map[string]string{}
	counts := map[string]int{}
	replace := strings.NewReplacer(".", "_", "-", "_")
	for _, name := range names {
		alias := replace.Replace(name)
		normalized[name] = alias
		counts[alias]++
	}
	for name, alias := range normalized {
		if counts[alias] > 1 || alias[0] == '_' || alias[0] <= '9' || strings.Contains(reserved, " "+alias+" ") {
			normalized[name] = "_mcp_" + hex.EncodeToString([]byte(name))
		}
	}
	return normalized
}

func python(tools []mcpcode.Tool, raw []byte) []byte {
	groups := make(map[string][]string)
	for _, tool := range tools {
		conn, name, _ := strings.Cut(tool.Name, "__")
		groups[conn] = append(groups[conn], name)
	}
	names := slices.Sorted(maps.Keys(groups))
	connectors := aliases(names)
	var src, init bytes.Buffer
	src.WriteString(pythonHeader + pythonImports)
	// A JSON string literal is also a valid Python string literal. Double
	// encoding keeps backslashes, newlines and quotes in untrusted schemas inert.
	literal, _ := json.Marshal(string(raw))
	fmt.Fprintf(&src, "_snapshot = json.loads(%s)\n", literal)
	src.WriteString(pythonRuntime)
	for i, conn := range names {
		methods := aliases(groups[conn])
		fmt.Fprintf(&src, "\n\nclass _Connector%d:\n    def __init__(self, call):\n        self._call = call\n", i)
		fmt.Fprintf(&init, "        self.%s = _Connector%d(self.call)\n", connectors[conn], i)
		for _, name := range groups[conn] {
			wire := conn + "__" + name
			fmt.Fprintf(&src, "\n    def %s(self, /, **args):\n        return self._call(%q, args)\n", methods[name], wire)
		}
		src.WriteByte('\n')
		for _, name := range groups[conn] {
			fmt.Fprintf(&src, "ALIASES[%q] = %q\n", conn+"__"+name, connectors[conn]+"."+methods[name])
		}
	}
	src.WriteString("\n\nclass _Client:\n    def __init__(self, run):\n        self._run = run\n")
	src.Write(init.Bytes())
	src.WriteString(pythonClient)
	return src.Bytes()
}

const pythonImports = `"""Caller-scoped MCP tools. Requires Python 3.8+ and the AIPlex CLI or a custom runner."""
import json
import subprocess

`

const pythonRuntime = `CATALOG = _snapshot["catalog"]
ACCESS_POINT = _snapshot["access_point"]
TOOLS = {t["name"]: t for t in _snapshot["tools"]}
ALIASES = {}


def _run(request):
    try:
        proc = subprocess.run(
            ["aiplex", "mcp", "code", ACCESS_POINT, "--run", "-"],
            input=json.dumps(request, allow_nan=False).encode("utf-8"),
            capture_output=True, timeout=60,
        )
    except (OSError, subprocess.TimeoutExpired):
        raise RuntimeError("AIPlex failed to start or timed out. Check your CLI and context.") from None
    if proc.returncode:
        _, code, text = proc.stderr.decode("utf-8", "replace").partition("QUOTA_BUDGET_EXHAUSTED")
        if code:
            raise RuntimeError(code + text.partition("\n")[0])
        if b"catalog changed" in proc.stderr.lower():
            raise RuntimeError("MCP catalog changed. Refresh and reload this SDK.")
        raise RuntimeError("AIPlex execution failed. Check access and refresh this SDK.")
    try:
        return json.loads(proc.stdout)
    except (ValueError, UnicodeError):
        raise RuntimeError("Invalid AIPlex result.") from None
`

const pythonClient = `
    def execute(self, source, data=None):
        result = self._run({"source": source, "input": data, "catalog": CATALOG})
        if not isinstance(result, dict) or result.get("catalog") != CATALOG or "value" not in result:
            raise RuntimeError("Missing or mismatched catalog result. Refresh and reload this SDK.")
        return result["value"]

    def call(self, name, args):
        if name not in TOOLS:
            raise KeyError(name)
        return self.execute("call(" + json.dumps(name) + ", input)", args)


def create_client(run=None):
    """Use the current CLI context, or supply a callback from request dict to result dict."""
    return _Client(_run if run is None else run)
`
