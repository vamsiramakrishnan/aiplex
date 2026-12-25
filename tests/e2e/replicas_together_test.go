//go:build e2e

package e2e

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// TestReplicasTogether states what callers and operators may expect of three replicas
// on one PostgreSQL database with the settings that the product ships with. The suite
// on two replicas repeats what one process does; these rules only show when many calls
// run at once or a replica is lost.
func TestReplicasTogether(t *testing.T) {
	const limit = 60 // calls a minute
	f := startReplicas(t, 3, "AIPLEX_RATE_LIMIT_BACKEND=store", "AIPLEX_CALLER_RATE_LIMIT_RPM="+strconv.Itoa(limit), "AIPLEX_ADMIN_RATE_LIMIT_RPM=100000")
	f.mustCLI("budgets", "create", "ceiling", "--unit", "cost", "--currency", "USD", "--amount", "1000", "--window", "month",
		"--group", "developers", "--include-tool-calls", "--include-agent-calls")
	callers := make([]string, 20)
	for i := range callers {
		callers[i] = f.caller("developer-" + strconv.Itoa(i))
	}

	t.Run("one limit for all replicas", func(t *testing.T) {
		eager := f.caller("eager")
		answers := map[string]int{}
		for range 6 { // The window opens with the first call and lasts a minute.
			for answer, n := range f.atOnce(30, []call{modelCall, toolCall}, eager) {
				answers[answer] += n
			}
		}
		if want := map[string]int{"200": limit, "429 RATE_LIMITED": 180 - limit}; !maps.Equal(answers, want) {
			t.Errorf("180 calls of one caller: %v, want %v", answers, want)
		}
	})

	t.Run("calls at once", func(t *testing.T) {
		f.stack.Models.Delay.Store(int64(200 * time.Millisecond))
		defer f.stack.Models.Delay.Store(0)
		if answers := f.atOnce(60, everyCall, callers...); answers["200"] != 60 {
			t.Errorf("a ceiling for the whole tenant leaves room for all of 60 calls: %v", answers)
		}
	})

	t.Run("one developer cannot shut others out", func(t *testing.T) {
		server, err := url.Parse(f.servers[0])
		if err != nil {
			t.Fatal(err)
		}
		// One developer sends requests that never end, until the replica takes no more of them.
		var open []net.Conn
		defer func() {
			for _, conn := range open {
				_ = conn.Close()
			}
		}()
		eventually(t, 20*time.Second, func() error {
			for range 20 {
				conn, err := net.Dial("tcp", server.Host)
				if err != nil {
					return err
				}
				open = append(open, conn)
				if _, err := fmt.Fprintf(conn, "POST /api/v1/me/top-up-requests HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 64\r\n\r\n{", server.Host, callers[0]); err != nil {
					return err
				}
			}
			if r := f.do("GET", "/api/v1/me/budgets", "", "Authorization", "Bearer "+callers[0]); r.Status == http.StatusOK {
				return fmt.Errorf("the replica still answers this developer after %d requests", len(open))
			}
			return nil
		})
		if r := f.do("GET", "/api/v1/budgets", "", f.auth()...); r.Status != 200 {
			t.Errorf("an operator gets %d %.200s", r.Status, r.Body)
		}
		if r := f.do("GET", "/api/v1/me/budgets", "", "Authorization", "Bearer "+callers[1]); r.Status != 200 {
			t.Errorf("another developer gets %d %.200s", r.Status, r.Body)
		}
		for _, call := range everyCall {
			if answer := f.send(f.servers[0], call, callers[1]); answer != "200" {
				t.Errorf("another developer's call to %s gets %s", call.path, answer)
			}
		}
	})

	t.Run("a replica is lost and a model takes its time", func(t *testing.T) {
		f.stack.Models.Delay.Store(int64(20 * time.Second))
		defer f.stack.Models.Delay.Store(0)
		sent := len(f.stack.Models.Requests())
		slow := make(chan string, 1)
		go func() { slow <- f.send(f.servers[0], modelCall, callers[1]) }()
		for i := range 5 {
			go f.send(f.servers[2], modelCall, callers[2+i])
		}
		eventually(t, 15*time.Second, func() error {
			if n := len(f.stack.Models.Requests()) - sent; n != 6 {
				return fmt.Errorf("%d of 6 calls have reached the model", n)
			}
			return nil
		})
		f.kill()
		if answer := <-slow; answer != "200" {
			t.Errorf("a model that answers after 20 seconds: %s", answer)
		}
		eventually(t, 90*time.Second, func() error {
			if running := f.attempts("dispatching"); running != 0 {
				return fmt.Errorf("%d calls count as running", running)
			}
			return nil
		})
		if unknown := f.attempts("unknown"); unknown != 5 {
			t.Errorf("%d calls have an unknown end, want the 5 of the lost replica", unknown)
		}
	})

	// What the providers have served, at the prices of the local tariff, is what the budget says.
	models, tools, agents := len(f.stack.Models.Requests()), len(f.stack.MCP.CallBodies()), f.stack.Agent.Calls()
	spent := fmt.Sprintf("%.6f", float64(models-5+2*tools+2*agents)/1000)
	if status := budgetStatusOf(t, f.mustCLI("budgets", "status", "ceiling", "-o", "json")); status["spent"] != spent || status["reserved"] != "0.005000" {
		t.Errorf("%d model calls, 5 of them for a lost replica, %d tool calls and %d agent calls are %s USD and 0.005000 reserved; the budget says %v", models, tools, agents, spent, status)
	}
}

// call is a request to one of the planes. A true answer repeats the greeting.
type call struct{ path, body string }

const greeting = "hello there"

var (
	modelCall = call{"/ap/local/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"` + greeting + `"}]}`}
	toolCall  = call{"/ap/local/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"local-tools__echo","arguments":{"text":"` + greeting + `"}}}`}
	agentCall = call{"/api/v1/a2a/connections/local-agent/invoke", `{"operation":"query","payload":{"input":{"message":"` + greeting + `"}}}`}
	everyCall = []call{modelCall, toolCall, agentCall}

	errorCode = regexp.MustCompile(`"code":"(\w+)"`)
)

// replicas are API processes of one installation on a PostgreSQL schema of its own.
type replicas struct {
	*env
	database string
	servers  []string
	kill     func() // ends the last one without a warning
	client   *http.Client
}

func startReplicas(t *testing.T, n int, settings ...string) *replicas {
	t.Helper()
	if os.Getenv("AIPLEX_TEST_POSTGRES_DSN") == "" {
		t.Skip("needs AIPLEX_TEST_POSTGRES_DSN, the URL of a disposable PostgreSQL database")
	}
	binary := cmp.Or(os.Getenv("E2E_REPLICA_BINARY"), apiBin) // not the front of make e2e-replicas
	f := &replicas{database: emptySchema(t), client: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 100}}}
	f.env, _ = budgetEnv(t, func(o *devstack.Options) {
		o.APIBinary, o.UpstreamTimeout = binary, 0 // the default of the product
		o.Env = append(append(o.Env, "AIPLEX_STORAGE_BACKEND=postgres", "AIPLEX_DATABASE_URL="+f.database), settings...)
	})
	f.servers = []string{f.stack.APIURL}
	for len(f.servers) < n {
		address, stop := startReplica(f.env, binary, apiArgs...)
		f.servers, f.kill = append(f.servers, address), func() { stop(syscall.SIGKILL) }
	}
	for _, server := range f.servers {
		eventually(t, time.Minute, func() error {
			resp, err := http.Get(server + "/readyz")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return errString(resp.Status)
			}
			return nil
		})
	}
	return f
}

// caller returns the token of a developer who may make every call.
func (f *replicas) caller(subject string) string {
	f.t.Helper()
	token, err := f.stack.Issuer.Mint(map[string]any{"sub": subject, "groups": []string{"developers"}}, time.Hour)
	if err != nil {
		f.t.Fatal(err)
	}
	f.setScopes(subject, "llm:model:mock-gpt", "llm:surface:local-models:*", "mcp:tools:echo", "a2a:agent:local-agent:query")
	return token
}

func (f *replicas) setScopes(subject string, scopes ...string) {
	f.t.Helper()
	id := auth.CanonicalPrincipalID(f.stack.IssuerURL, devstack.DevPoolID, subject)
	if _, err := aiplex.NewClient(f.stack.APIURL, aiplex.WithToken(f.stack.Token)).SetUserScopes(f.t.Context(), id, scopes); err != nil {
		f.t.Fatal(err)
	}
}

// send makes a call and returns its status, with the reason unless the answer is a true one.
func (f *replicas) send(server string, c call, token string) string {
	req, err := http.NewRequest("POST", server+c.path, strings.NewReader(c.body))
	if err != nil {
		return err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := f.client.Do(req)
	if err != nil {
		return err.Error()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	switch {
	case err != nil:
		return err.Error()
	case resp.StatusCode == http.StatusOK && strings.Contains(string(body), greeting):
		return "200"
	}
	if code := errorCode.FindSubmatch(body); code != nil {
		body = bytes.ToUpper(code[1])
	}
	return fmt.Sprintf("%d %s", resp.StatusCode, body)
}

// atOnce spreads n calls that overlap over the replicas and counts the answers.
func (f *replicas) atOnce(n int, calls []call, tokens ...string) map[string]int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	answers := map[string]int{}
	for i := range n {
		wg.Go(func() {
			answer := f.send(f.servers[i%len(f.servers)], calls[i/len(f.servers)%len(calls)], tokens[i%len(tokens)])
			mu.Lock()
			defer mu.Unlock()
			answers[answer]++
		})
	}
	wg.Wait()
	return answers
}

// attempts counts the calls that quota has in a state.
func (f *replicas) attempts(state string) int {
	f.t.Helper()
	var page struct{ Records []json.RawMessage }
	out := f.mustCLI("quota", "inventory", "attempts", "--state", state, "--older-than", "0s", "-o", "json").Out
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		f.t.Fatalf("%v: %s", err, out)
	}
	return len(page.Records)
}
