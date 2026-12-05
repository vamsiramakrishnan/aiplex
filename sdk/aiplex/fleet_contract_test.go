package aiplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
)

// fleetFixture is schemas/control-plane/testdata/fleet.json. The handler test
// in internal/api proves the server sends these responses; this test proves
// the Go client reads them. The Python and TypeScript SDK tests replay the same
// file through their transports.
type fleetFixture struct {
	Scenarios []struct {
		Name  string `json:"name"`
		Steps []struct {
			Method  string          `json:"method"`
			Path    string          `json:"path"`
			IfMatch *string         `json:"if_match"`
			Body    json.RawMessage `json:"body"`
			Expect  struct {
				Status int            `json:"status"`
				ETag   string         `json:"etag"`
				Code   string         `json:"code"`
				Fields map[string]any `json:"fields"`
			} `json:"expect"`
			ResponseBody json.RawMessage `json:"response_body"`
		} `json:"steps"`
	} `json:"scenarios"`
}

func fixtureValue(body any, path string) (any, bool) {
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

func TestSharedFleetFixtureDecodesInTheGoClient(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/fleet.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture fleetFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Scenarios) != 4 {
		t.Fatalf("scenarios: %d", len(fixture.Scenarios))
	}
	for _, sc := range fixture.Scenarios {
		for i, st := range sc.Steps {
			t.Run(fmt.Sprintf("%s/%d %s %s", sc.Name, i, st.Method, st.Path), func(t *testing.T) {
				var seen struct{ method, path, ifMatch string }
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					seen.method, seen.path, seen.ifMatch = r.Method, r.URL.Path, r.Header.Get("If-Match")
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "application/json")
					if st.Expect.ETag != "" {
						w.Header().Set("ETag", st.Expect.ETag)
					}
					w.WriteHeader(st.Expect.Status)
					_, _ = w.Write(st.ResponseBody)
				}))
				defer server.Close()
				c := NewClient(server.URL, WithToken("fixture-token"))
				rev := uint64(0)
				if st.IfMatch != nil {
					rev, _ = strconv.ParseUint(*st.IfMatch, 10, 64)
				}
				var result any
				err := fleetFixtureCall(c, st.Method, st.Path, st.Body, rev, st.IfMatch != nil, &result)
				if seen.method != st.Method || seen.path != st.Path {
					t.Fatalf("client sent %s %s", seen.method, seen.path)
				}
				if st.IfMatch != nil && seen.ifMatch != *st.IfMatch {
					t.Fatalf("client sent If-Match %q, want %q", seen.ifMatch, *st.IfMatch)
				}
				if st.IfMatch == nil && seen.ifMatch != "" && seen.ifMatch != "0" {
					t.Fatalf("client sent If-Match %q for a step without one", seen.ifMatch)
				}

				if st.Expect.Code != "" {
					var apiErr *Error
					if !errors.As(err, &apiErr) {
						t.Fatalf("want *Error, got %T %v", err, err)
					}
					if apiErr.StatusCode != st.Expect.Status || apiErr.Code != st.Expect.Code {
						t.Fatalf("status %d code %q, want %d %q", apiErr.StatusCode, apiErr.Code, st.Expect.Status, st.Expect.Code)
					}
					if IsRevisionConflict(err) != (st.Expect.Code == "REVISION_CONFLICT") || IsRevisionRequired(err) != (st.Expect.Code == "REVISION_REQUIRED") {
						t.Errorf("revision classification wrong for %s", st.Expect.Code)
					}
					var wire any
					_ = json.Unmarshal(st.ResponseBody, &wire)
					for path, want := range st.Expect.Fields {
						if !strings.HasPrefix(path, "details.") {
							t.Fatalf("error step field %s is not under details", path)
						}
						got, ok := fixtureValue(map[string]any{"details": apiErr.Details}, path)
						if !ok || !reflect.DeepEqual(got, want) {
							t.Errorf("%s = %v (present %v), want %v", path, got, ok, want)
						}
					}
					return
				}

				if err != nil {
					t.Fatal(err)
				}
				// The decoded value, written back, carries the fields the
				// scenario promises.
				out, _ := json.Marshal(result)
				var wire any
				_ = json.Unmarshal(out, &wire)
				for path, want := range st.Expect.Fields {
					got, ok := fixtureValue(wire, path)
					if !ok && want == float64(0) {
						continue // a zero the client type omits
					}
					if !ok || !reflect.DeepEqual(got, want) {
						t.Errorf("%s = %v (present %v), want %v in %s", path, got, ok, want, out)
					}
				}
				// The ETag is the quoted revision of the record it came with.
				if st.Expect.ETag != "" {
					if revision, ok := fixtureValue(wire, "revision"); ok {
						if st.Expect.ETag != fmt.Sprintf("\"%v\"", revision) {
							t.Errorf("ETag %s does not quote revision %v", st.Expect.ETag, revision)
						}
					}
					if detail, ok := fixtureValue(wire, "device.revision"); ok && st.Expect.ETag != fmt.Sprintf("\"%v\"", detail) {
						t.Errorf("ETag %s does not quote revision %v", st.Expect.ETag, detail)
					}
				}
			})
		}
	}
}

func fleetFixtureCall(c *Client, method, path string, body json.RawMessage, rev uint64, hasMatch bool, out *any) error {
	ctx := context.Background()
	id := path[strings.LastIndex(path, "/")+1:]
	switch {
	case method == "PUT" && strings.Contains(path, "/rings/"):
		var spec fleet.Ring
		if err := json.Unmarshal(body, &spec); err != nil {
			return err
		}
		rec, err := c.PutFleetRing(ctx, spec, rev)
		*out = rec
		return err
	case method == "PUT" && strings.Contains(path, "/rollouts/"):
		var spec fleet.Rollout
		if err := json.Unmarshal(body, &spec); err != nil {
			return err
		}
		rec, err := c.PutFleetRollout(ctx, spec, rev)
		*out = rec
		return err
	case method == "GET" && strings.Contains(path, "/rings/"):
		rec, err := c.GetFleetRing(ctx, id)
		*out = rec
		return err
	case method == "GET" && strings.Contains(path, "/rollouts/"):
		rec, err := c.GetFleetRollout(ctx, id)
		*out = rec
		return err
	case method == "DELETE" && !hasMatch:
		// The typed method refuses to send a delete without a revision, so
		// the 428 the server answers is read through the shared transport.
		return c.do(ctx, method, path, nil, nil)
	case method == "POST" && path == "/api/v1/fleet/devices":
		var req fleet.EnrollRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return err
		}
		rec, err := c.EnrollFleetDevice(ctx, req)
		*out = rec
		return err
	case method == "POST" && path == "/api/v1/fleet/receipts":
		var req fleet.Receipt
		if err := json.Unmarshal(body, &req); err != nil {
			return err
		}
		res, err := c.SubmitFleetReceipt(ctx, req)
		*out = res
		return err
	case method == "POST" && strings.HasSuffix(path, "/decisions"):
		var req fleet.DecisionRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return err
		}
		res, err := c.DecideFleetRollout(ctx, strings.Split(path, "/")[5], rev, req)
		*out = res
		return err
	}
	return fmt.Errorf("fixture step %s %s has no client call", method, path)
}
