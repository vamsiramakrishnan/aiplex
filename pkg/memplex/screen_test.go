package memplex_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// Like the rules of the product, these find whole words only: a name or number that runs
// into the next one is not found.
var ruled = regexp.MustCompile(`\bSECRET\d\b|\b777\b`)

// Generated values are stored once under a hook that masks, and once under one that
// refuses. The refusal sees names and numbers too, the mask changes strings only.
func TestRulesSeeAllOfAValueAndChangeOnlyItsStrings(t *testing.T) {
	ann := sharing.Caller{TenantID: "t1", PrincipalID: "ann"}
	withHook := func(hook memplex.HookFunc) *memplex.Service {
		svc := memplex.NewService(resources.NewMemoryStore(), memplex.WithHook(hook))
		if _, err := svc.CreateNamespace(t.Context(), ann, memplex.NamespaceSpec{ID: "notes"}); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	masking := withHook(func(_ context.Context, text string) (string, bool, string, error) {
		return ruled.ReplaceAllString(text, "[MASK]"), false, "", nil
	})
	refusing := withHook(func(_ context.Context, text string) (string, bool, string, error) {
		return "", ruled.MatchString(text), "found", nil
	})
	rapid.Check(t, func(t *rapid.T) {
		d := &document{t: t}
		d.value(3)
		in := memplex.PutEntryInput{Namespace: "notes", Key: "k", Value: json.RawMessage(d.sent.String())}
		if _, err := refusing.PutEntry(t.Context(), ann, in); errors.Is(err, memplex.ErrHookDenied) != d.matches || err != nil && !d.matches {
			t.Fatalf("%s: refused %v, want %t", in.Value, err, d.matches)
		}
		entry, err := masking.PutEntry(t.Context(), ann, in)
		if err != nil {
			t.Fatalf("%s: %v", in.Value, err)
		}
		if got, want := tokens(t, string(entry.Value)), tokens(t, d.masked.String()); !slices.Equal(got, want) {
			t.Fatalf("%s\n was stored as %s\n want %s", in.Value, entry.Value, d.masked.String())
		}
		var compact bytes.Buffer
		if _ = json.Compact(&compact, in.Value); !d.matches && compact.String() != string(entry.Value) {
			t.Fatalf("%s has nothing to mask and was stored as %s", in.Value, entry.Value)
		}
	})
}

// A document is a JSON value as a client writes it, and with its strings masked.
type document struct {
	t            *rapid.T
	sent, masked strings.Builder
	matches      bool
}

func (d *document) add(text string) {
	d.sent.WriteString(text)
	d.masked.WriteString(text)
}

func (d *document) pick(label string, from ...string) string {
	return rapid.SampledFrom(from).Draw(d.t, label)
}

// literal writes a text with some of its characters escaped.
func (d *document) literal(text string) string {
	var out strings.Builder
	for _, r := range text {
		if r == '"' || r == '\\' || r < ' ' || rapid.Bool().Draw(d.t, "escaped") {
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	return `"` + out.String() + `"`
}

func (d *document) text(text string) string {
	for range rapid.IntRange(0, 5).Draw(d.t, "parts") {
		text += d.pick("part", "SECRET1", "SECRET2", "777", " ", "\n", `"`, `\`, "é", "<", ":", "]", "7")
	}
	d.matches = d.matches || ruled.MatchString(text)
	return text
}

func (d *document) value(depth int) {
	d.sent.WriteString(d.pick("space", "", " ", "\n\t"))
	kind := d.pick("kind", "text", "number", "number", "word", "[", "{")
	switch {
	case kind == "text" || depth == 0:
		text := d.text("")
		d.sent.WriteString(d.literal(text))
		d.masked.WriteString(d.literal(ruled.ReplaceAllString(text, "[MASK]")))
	case kind == "number":
		number := d.pick("number", "0", "-1.50e+3", "777", "777", "17981598795250000001")
		d.matches = d.matches || ruled.MatchString(number)
		d.add(number)
	case kind == "word":
		d.add(d.pick("word", "true", "false", "null"))
	default:
		d.add(kind)
		for i := range rapid.IntRange(0, 4).Draw(d.t, "size") {
			if i > 0 {
				d.add(",")
			}
			if kind == "{" {
				d.add(d.literal(d.text(fmt.Sprint(i, " "))) + d.pick("space", "", " ") + ":")
			}
			d.value(depth - 1)
		}
		d.add(map[string]string{"[": "]", "{": "}"}[kind])
	}
}

// tokens returns the strings, names, numbers and brackets of a JSON value in order.
func tokens(t *rapid.T, value string) (out []string) {
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		out = append(out, fmt.Sprintf("%T %v", token, token))
	}
}
