package mcptask_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

type object = map[string]any
type fixture struct{ query, reply object }

// The checked-in JSON is the program under test. Only the reads are fixtures.
func TestReviewedTaskExamples(t *testing.T) {
	t.Run("release", releaseCheck)
	t.Run("fleet", fleetCheck)
}

func reviewed(t *testing.T, file string, reads map[string]*fixture) (object, func(*testing.T, bool)) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := mcpcode.ParseTaskSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	var tools []mcpcode.Tool
	for name := range reads {
		tools = append(tools, mcpcode.Tool{Name: name, InputSchema: json.RawMessage(`{"type":"object"}`), OutputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	spec.Contract, err = mcpcode.PlanTask(spec, tools)
	if err != nil {
		t.Fatal(err)
	}
	return spec.Input.(object), func(t *testing.T, want bool) {
		t.Helper()
		calls := map[string]int{}
		read := func(_ context.Context, name string, args map[string]any) (any, error) {
			calls[name]++
			if !reflect.DeepEqual(args, reads[name].query) {
				t.Fatalf("unexpected %s query: %#v", name, args)
			}
			return object{"structuredContent": reads[name].reply}, nil
		}
		_, passed, err := mcpcode.ExecuteTask(t.Context(), spec, tools, read, read)
		if err != nil || passed != want {
			t.Fatalf("got passed=%v err=%v, want %v", passed, err, want)
		}
		if want {
			for name := range reads {
				if calls[name] != 1 {
					t.Fatalf("expected one %s read, got %d", name, calls[name])
				}
			}
		}
	}
}

func releaseCheck(t *testing.T) {
	reads := map[string]*fixture{"releases__artifacts": {}, "builds__receipt": {}, "tap__resolve": {}}
	input, run := reviewed(t, "release.json", reads)
	target := input["target"].(object)
	reads["builds__receipt"].query = target
	reads["tap__resolve"].query = object{"repository": target["repository"], "platform": target["platform"]}
	reads["releases__artifacts"].query = object{"repository": target["repository"], "platform": target["platform"], "tag": input["tag"]}
	for _, tc := range []string{
		"match", "draft", "duplicate", "empty", "partial", "incorrect_id", "stale_tap",
		"different_commit", "wrong_platform", "wrong_digest", "wrong_repo", "unverified_build", "empty_digest",
	} {
		t.Run(tc, func(t *testing.T) {
			digest := strings.Repeat("a", 64)
			release := object{"release_id": input["release_id"], "target": maps.Clone(target), "tag": input["tag"], "sha256": digest, "draft": false}
			artifacts := object{"complete": true, "records": []object{release}}
			build := object{"verified": true, "target": maps.Clone(target), "sha256": digest}
			tap := object{"release_id": input["release_id"], "tag": input["tag"], "target": maps.Clone(target), "sha256": digest}
			switch tc {
			case "draft":
				release["draft"] = true
			case "duplicate":
				artifacts["records"] = []object{release, release}
			case "empty":
				artifacts["records"] = []object{}
			case "partial":
				artifacts["complete"] = false
			case "incorrect_id":
				release["release_id"] = "426"
			case "stale_tap":
				tap["tag"] = "v1.3.9"
			case "different_commit":
				build["target"].(object)["commit"] = strings.Repeat("b", 40)
			case "wrong_platform":
				release["target"].(object)["platform"] = "linux-arm64"
			case "wrong_repo":
				tap["target"].(object)["repository"] = "another/widget"
			case "wrong_digest":
				tap["sha256"] = strings.Repeat("b", 64)
			case "unverified_build":
				build["verified"] = false
			case "empty_digest":
				release["sha256"], build["sha256"], tap["sha256"] = "", "", ""
			}
			reads["releases__artifacts"].reply, reads["builds__receipt"].reply, reads["tap__resolve"].reply = artifacts, build, tap
			run(t, tc == "match")
		})
	}
}

func fleetCheck(t *testing.T) {
	reads := map[string]*fixture{"inventory__assigned": {}, "traffic__observations": {}}
	scope, run := reviewed(t, "fleet.json", reads)
	for _, v := range reads {
		v.query = scope
	}
	for _, tc := range []string{
		"match", "empty", "partial_inventory", "partial_observations", "missing", "unknown",
		"not_routed", "direct_open", "unverified", "different_scope", "wrong_window", "unassigned",
	} {
		t.Run(tc, func(t *testing.T) {
			inventory := object{"scope": scope, "complete": true, "ids": []string{"a", "b"}}
			a := object{"id": "a", "routed": true, "direct_blocked": true, "identity_verified": true}
			b := maps.Clone(a)
			b["id"] = "b"
			obs := object{"scope": maps.Clone(scope), "complete": true, "records": []object{a, b}}
			switch tc {
			case "empty":
				inventory["ids"], obs["records"] = []string{}, []object{}
			case "partial_inventory":
				inventory["complete"] = false
			case "partial_observations":
				obs["complete"] = false
			case "missing":
				obs["records"] = []object{a}
			case "unknown":
				b["routed"] = nil
			case "not_routed":
				b["routed"] = false
			case "direct_open":
				b["direct_blocked"] = false
			case "unverified":
				delete(b, "identity_verified")
			case "different_scope":
				obs["scope"].(object)["inventory_revision"] = "r16"
			case "wrong_window":
				obs["scope"].(object)["window_start"] = "2026-12-18T09:00:00Z"
			case "unassigned":
				b["id"] = "c"
			}
			reads["inventory__assigned"].reply, reads["traffic__observations"].reply = inventory, obs
			run(t, tc == "match")
		})
	}
}
