package apiserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

func TestOpenBodiesShareTheLimit(t *testing.T) {
	type request struct {
		caller string
		length int64
		reason string // of the refusal
	}
	const full, share = telemetry.ShedBodyLimit, telemetry.ShedCallerBodyShare
	for _, tc := range []struct {
		name     string
		requests []request
		size     int64 // of all that are open in the end
	}{
		{"one caller leaves a quarter to the others", []request{{"a", 50, ""}, {"a", 25, ""}, {"a", 1, share}, {"b", 25, ""}, {"c", 1, full}}, 100},
		{"two callers leave more", []request{{"a", 40, ""}, {"b", 40, ""}, {"a", 10, share}, {"b", 10, share}, {"c", 10, ""}}, 90},
		{"a body larger than the limit", []request{{"a", 500, ""}, {"b", 25, ""}, {"c", 1, full}}, 100},
		{"no room for one", []request{{"a", 30, ""}, {"b", 500, full}}, 30},
		{"unknown length", []request{{"a", -1, ""}, {"b", -1, ""}, {"c", 21, full}, {"c", 20, ""}}, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := &openBodies{limit: 100, longest: 40, held: map[holder]int64{}}
			for i, r := range tc.requests {
				if _, reason := bodies.open(holder{caller: r.caller}, &http.Request{ContentLength: r.length, Body: http.NoBody}); reason != r.reason {
					t.Errorf("request %d, %d bytes of %s: %q, want %q", i+1, r.length, r.caller, reason, r.reason)
				}
			}
			if bodies.size != tc.size {
				t.Errorf("%d bytes are open, want %d", bodies.size, tc.size)
			}
		})
	}
}

// A body of unknown length counts for what it held once that has arrived. It ends to
// count when its handler lets go of it, and then once.
func TestOpenBodyCountsForWhatItHolds(t *testing.T) {
	bodies := &openBodies{limit: 100, longest: 40, held: map[holder]int64{}}
	body, _ := bodies.open(holder{caller: "a"}, &http.Request{ContentLength: -1, Body: io.NopCloser(strings.NewReader("0123456789"))})
	other, _ := bodies.open(holder{caller: "a"}, &http.Request{ContentLength: 5, Body: http.NoBody})
	for _, step := range []struct {
		name string
		do   func()
		size int64
	}{
		{"open", func() {}, 45},
		{"read in part", func() { _, _ = body.Read(make([]byte, 5)) }, 45},
		{"read to the end", func() { _, _ = io.ReadAll(body) }, 15},
		{"closed", func() { _ = body.Close() }, 5},
		{"closed again", func() { _ = body.Close() }, 5},
		{"its handler has returned", func() { body.shrink(0) }, 5},
		{"all have ended", func() { other.shrink(0) }, 0},
	} {
		if step.do(); bodies.size != step.size || bodies.held[holder{caller: "a"}] != step.size {
			t.Errorf("%s: %d bytes are open, %v by holder, want %d", step.name, bodies.size, bodies.held, step.size)
		}
	}
	if len(bodies.held) != 0 {
		t.Errorf("%v is held in the end", bodies.held)
	}
}

// A request that does not fit is refused in the shape of its route, and passes once another
// has let go of its body. The refusal must reach a client that reads nothing before it has
// sent its whole body. Neither the answer nor the log holds anything of a prompt.
func TestBodiesThatDoNotFitAreRefused(t *testing.T) {
	logs := &syncLogBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(logs)
	t.Cleanup(func() { log.Logger = previous })
	reader := useManualMetrics(t)
	const path, size = "/ap/team/v1beta/models/gemini:streamGenerateContent", config.DefaultMaxModelBodyBytes // more than a connection buffers
	prompt := `{"contents":"a secret prompt"}`
	prompt += strings.Repeat(" ", int(size)-len(prompt))
	cfg := &config.Config{MaxInFlightBodyBytes: 4 * size, QueueTimeout: 2 * time.Second}
	l := newLoadShedder(cfg, func(*http.Request) string { return telemetry.LaneGateway })
	opened, letGo, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := l.admit(l.share(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Header.Get("Stay") == "" {
			return
		}
		opened <- struct{}{}
		<-letGo
		_ = r.Body.Close()
		opened <- struct{}{}
		<-release
	})))
	addr := listenAPI(t, cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = r.Header.Get("From") + ":1" // the caller, who is not signed in
		h.ServeHTTP(w, r)
	}))
	send := func(from string) (*http.Response, string) {
		t.Helper()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: api\r\nFrom: %s\r\nContent-Length: %d\r\n\r\n%s", path, from, size, prompt); err != nil {
			t.Fatalf("the connection broke before the client had sent its body: %v", err)
		}
		res, err := answerTo(c)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		return res, string(raw)
	}
	refused := func(from string, status int, code, reason, retryAfter string) {
		t.Helper()
		res, body := send(from)
		var answer struct {
			Error struct {
				Details []struct{ Metadata map[string]string }
			}
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil || len(answer.Error.Details) == 0 {
			t.Fatalf("not a Google error: %v %s", err, body)
		}
		if res.StatusCode != status || res.Header.Get(errorcode.Header) != code || res.Header.Get("Retry-After") != retryAfter ||
			answer.Error.Details[0].Metadata["reason"] != reason || answer.Error.Details[0].Metadata["retryable"] != "true" {
			t.Errorf("answer %d %v %s, want %d %s %s", res.StatusCode, res.Header, body, status, code, reason)
		}
	}
	answers := make(chan string)
	for _, from := range []string{"192.0.2.1", "192.0.2.1", "192.0.2.1", "192.0.2.2"} {
		go func() {
			r, _ := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(prompt))
			r.Header = http.Header{"From": {from}, "Stay": {"yes"}}
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				answers <- err.Error()
				return
			}
			_ = res.Body.Close()
			answers <- res.Status
		}()
		<-opened
	}
	refused("192.0.2.3", http.StatusServiceUnavailable, CodeServerOverloaded, telemetry.ShedBodyLimit, "2")
	letGo <- struct{}{}
	<-opened
	refused("192.0.2.1", http.StatusTooManyRequests, "RATE_LIMITED", telemetry.ShedCallerBodyShare, "1")
	if res, body := send("192.0.2.3"); res.StatusCode != http.StatusOK {
		t.Errorf("a request that fits: %d %s", res.StatusCode, body)
	}
	for range 3 {
		letGo <- struct{}{}
		<-opened
	}
	close(release)
	for range 4 {
		if got := <-answers; got != "200 OK" {
			t.Errorf("an open request was answered %s", got)
		}
	}
	if values := metricValues(t, reader); values[telemetry.MetricHTTPRequestsShed+"{body_limit}"] != 1 || values[telemetry.MetricHTTPRequestsShed+"{caller_body_share}"] != 1 {
		t.Errorf("metrics %v", values)
	}
	for _, want := range []string{
		`"reason":"body_limit"`, `"reason":"caller_body_share"`, `"max_body_bytes":33554432`, `"body_bytes":33554432`, `"body_bytes":25165824`,
		`"largest_caller":"addr:192.0.2.1"`, `"largest_caller_body_bytes":25165824`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, logs)
		}
	}
	if strings.Contains(logs.String(), "secret") {
		t.Errorf("the log holds a prompt:\n%s", logs)
	}
}

// A client that asks before it sends its body is refused before that. The refusal waits
// neither for a body that no model call may have nor, for long, for one that stops arriving.
func TestRefusalWaitsOnlyForABodyThatComes(t *testing.T) {
	cfg := &config.Config{MaxInFlightBodyBytes: 100, ReadHeaderTimeout: 200 * time.Millisecond}
	l := newLoadShedder(cfg, func(*http.Request) string { return telemetry.LaneGateway })
	l.lanes[telemetry.LaneGateway].bodies.size = 100
	addr := listenAPI(t, cfg, l.admit(l.share(http.NotFoundHandler())))
	for _, tc := range []struct {
		name, header, body string
		status             int
	}{
		{"asks first", "Expect: 100-continue\r\nContent-Length: 64", "", http.StatusServiceUnavailable},
		{"too long", fmt.Sprintf("Content-Length: %d", config.DefaultMaxModelBodyBytes+1), "", http.StatusServiceUnavailable},
		{"unknown length", "Transfer-Encoding: chunked", "2\r\n{}\r\n0\r\n\r\n", http.StatusServiceUnavailable},
		{"stops", "Content-Length: 64", "{", http.StatusRequestTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err = io.WriteString(c, "POST /otlp/v1/logs HTTP/1.1\r\nHost: api\r\n"+tc.header+"\r\n\r\n"+tc.body); err != nil {
				t.Fatal(err)
			}
			if res, err := answerTo(c); err != nil || res.StatusCode != tc.status {
				t.Errorf("answer %+v %v, want %d", res, err, tc.status)
			}
		})
	}
}

// Bodies count as soon as their caller is verified, before anything of them has arrived.
// They keep out neither operators nor what callers ask for themselves, nor the
// settlements, also when all requests share one lane.
func TestOpenBodiesCountForGatewayCallsOnly(t *testing.T) {
	for name, adminSlots := range map[string]int{"lanes": 0, "one lane": -1} {
		t.Run(name, func(t *testing.T) {
			s := newAuthzServer(t, func(c *config.Config) { c.MaxInFlightBodyBytes, c.AdminMaxInFlight = 128, adminSlots })
			addr := listenAPI(t, s.cfg, s.handler)
			post := func(path, token, body string) (int, string) {
				t.Helper()
				r, err := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer "+token)
				res, err := http.DefaultClient.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				raw, _ := io.ReadAll(res.Body)
				return res.StatusCode, string(raw)
			}
			const evaluate = "/api/v1/egress/evaluate"
			var open []net.Conn
			for _, token := range []string{"no-role", "viewer"} {
				c, err := net.Dial("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				_, _ = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: api\r\nAuthorization: Bearer %s\r\nExpect: 100-continue\r\nContent-Length: 64\r\n\r\n", evaluate, token)
				if res, err := answerTo(c); err != nil || res.StatusCode != http.StatusContinue { // its handler waits for the body
					t.Fatalf("%s: %+v %v", token, res, err)
				}
				open = append(open, c)
			}
			full := func() bool {
				code, body := post(evaluate, "admin", "{}")
				return code == http.StatusServiceUnavailable && strings.Contains(body, `"reason":"body_limit"`)
			}
			if !full() {
				t.Error("two bodies of half the limit do not fill it")
			}
			for _, other := range []struct {
				path, token, body string
				code              int
			}{
				{"/api/v1/budgets/id-1/top-ups", "budget-adjuster", `{"amount":"1"}`, http.StatusNotFound},
				{"/api/v1/me/top-up-requests", "viewer", `{}`, http.StatusBadRequest},
				{api.EgressSettlePath, "viewer", `{"reservation_id":"r","http_status":200}`, http.StatusNotFound},
				{evaluate, "admin", "", http.StatusBadRequest},
			} {
				if code, body := post(other.path, other.token, other.body); code != other.code {
					t.Errorf("POST %s: %d %s, want %d", other.path, code, body, other.code)
				}
			}
			for _, c := range open {
				_ = c.Close()
			}
			wait.Until(t, 5*time.Second, "the bodies of the callers that have left to be given back", func() bool { return !full() })
		})
	}
}
