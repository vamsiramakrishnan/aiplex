package api

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The shared Fleet contract fixture (schemas/control-plane/testdata/fleet.json)
// is read by the Go, Python and TypeScript SDK tests as well. This test is what
// keeps it honest: every step runs through the real router and handlers, and
// the whole response must equal the recorded one.

const fleetFixturePath = "../../schemas/control-plane/testdata/fleet.json"

type fleetFixtureFile struct {
	Description   string               `json:"description"`
	Regenerate    string               `json:"regenerate"`
	Callers       map[string]string    `json:"callers"`
	Prerequisites fleetFixturePrereq   `json:"prerequisites"`
	Scenarios     []fleetFixtureScenar `json:"scenarios"`
}

type fleetFixturePrereq struct {
	AccessPoints []string `json:"access_points"`
	Agent        string   `json:"agent"`
	Bindings     []string `json:"bindings"`
}

type fleetFixtureScenar struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Steps       []fleetFixtureStep `json:"steps"`
}

type fleetFixtureStep struct {
	Source       string          `json:"source"`
	As           string          `json:"as"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	IfMatch      *string         `json:"if_match,omitempty"`
	Body         json.RawMessage `json:"body,omitempty"`
	Expect       fleetFixtureExp `json:"expect"`
	Schema       string          `json:"schema,omitempty"`
	Volatile     []string        `json:"volatile,omitempty"`
	ResponseBody json.RawMessage `json:"response_body,omitempty"`
}

type fleetFixtureExp struct {
	Status int            `json:"status"`
	ETag   string         `json:"etag,omitempty"`
	Code   string         `json:"code,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// fixturePlaceholder replaces the value of a volatile field in the recorded
// body; the real value is only checked for presence.
const fixturePlaceholder = "fixture-placeholder-not-a-real-value"

func fixtureField(body any, path string) (any, bool) {
	cur := body
	for _, seg := range strings.Split(path, ".") {
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[seg]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			cur = v[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func TestFleetSharedContractFixture(t *testing.T) {
	raw, err := os.ReadFile(fleetFixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var file fleetFixtureFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Scenarios) != 4 {
		t.Fatalf("scenarios: %d, want create_read, stale_if_match, receipt_replay, refused_promotion", len(file.Scenarios))
	}
	update := os.Getenv("AIPLEX_UPDATE_FLEET_FIXTURE") == "1"
	who := map[string]string{"admin": "ta-admin", "operator": "ta-op", "device": "ta-device1"}

	for si := range file.Scenarios {
		sc := &file.Scenarios[si]
		t.Run(sc.Name, func(t *testing.T) {
			f := newFleetFx(t)
			for _, ap := range file.Prerequisites.AccessPoints {
				f.seedAccessPoint("ta", ap)
			}
			if file.Prerequisites.Agent != fleetAgent || len(file.Prerequisites.Bindings) != 1 || file.Prerequisites.Bindings[0] != fleetBindingID(1) {
				t.Fatalf("prerequisites name %+v; the fixture fleet seeds agent %s and binding %s", file.Prerequisites, fleetAgent, fleetBindingID(1))
			}
			for i := range sc.Steps {
				st := &sc.Steps[i]
				caller, ok := who[st.As]
				if !ok {
					t.Fatalf("step %d: unknown caller %q", i, st.As)
				}
				match := ""
				if st.IfMatch != nil {
					match = *st.IfMatch
				}
				var body any
				if len(st.Body) > 0 {
					body = []byte(st.Body)
				}
				path := strings.TrimPrefix(st.Path, "/api/v1/fleet")
				if path == st.Path {
					t.Fatalf("step %d: path %q is not under /api/v1/fleet", i, st.Path)
				}
				resp := f.do(caller, st.Method, path, body, match)
				if resp.status != st.Expect.Status {
					t.Fatalf("step %d %s %s: status %d, want %d (%s)", i, st.Method, st.Path, resp.status, st.Expect.Status, resp.body)
				}
				if got := resp.header.Get("ETag"); got != st.Expect.ETag {
					t.Fatalf("step %d: ETag %q, want %q", i, got, st.Expect.ETag)
				}
				if st.Expect.Code != "" && resp.code() != st.Expect.Code {
					t.Fatalf("step %d: code %q, want %q (%s)", i, resp.code(), st.Expect.Code, resp.body)
				}
				if st.Expect.Code == "" && resp.status >= 400 {
					t.Fatalf("step %d: unexpected refusal %s", i, resp.body)
				}
				var got any
				if len(resp.body) > 0 {
					if err := json.Unmarshal(resp.body, &got); err != nil {
						t.Fatalf("step %d: body is not JSON: %v", i, err)
					}
				}
				for _, path := range st.Volatile {
					v, ok := fixtureField(got, path)
					if !ok || v == "" || v == nil {
						t.Fatalf("step %d: volatile field %s is missing from %s", i, path, resp.body)
					}
					got.(map[string]any)[path] = fixturePlaceholder
				}
				for path, want := range st.Expect.Fields {
					have, ok := fixtureField(got, path)
					if !ok || !reflect.DeepEqual(have, want) {
						t.Fatalf("step %d: %s is %v (present %v), want %v in %s", i, path, have, ok, want, resp.body)
					}
				}
				if update {
					out, _ := json.Marshal(got)
					st.ResponseBody = out
					continue
				}
				var recorded any
				if err := json.Unmarshal(st.ResponseBody, &recorded); err != nil {
					t.Fatalf("step %d: response_body: %v", i, err)
				}
				if !reflect.DeepEqual(got, recorded) {
					t.Fatalf("step %d %s %s drifted from the fixture\n got: %s\nwant: %s\nrerun with AIPLEX_UPDATE_FLEET_FIXTURE=1 and review the diff", i, st.Method, st.Path, resp.body, st.ResponseBody)
				}
			}
		})
	}
	if update {
		out, err := json.MarshalIndent(file, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out, []byte("Bearer ")) {
			t.Fatal("fixture must not carry a credential")
		}
		if err := os.WriteFile(fleetFixturePath, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
