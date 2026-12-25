//go:build e2e

package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// A caller goes on with a conversation after an operator has saved the model
// surface again. Nobody else can.
func TestConversationsOutliveASavedSurface(t *testing.T) {
	e, alice := conversationEnv(t)
	first := begin(t, e.stack.APIURL, e.stack.Token)
	for range 2 {
		saveSurface(e, e.stack.APIURL, "local-responses")
		goesOn(t, e.stack.APIURL, e.stack.Token, first)
		if status, _ := converse(t, e.stack.APIURL, alice, first); status != http.StatusForbidden {
			t.Fatalf("next turn of another user: %d", status)
		}
	}
}

// conversationEnv is a server with the sample configuration and a second user of it.
func conversationEnv(t *testing.T, opts ...stackOption) (e *env, other string) {
	t.Helper()
	e = start(t, opts...)
	if _, err := e.stack.Seed(t.Context(), devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	alice := e.mustMint(`{"user":"alice"}`)
	e.mustCLI("agents", "user-scopes", "set", alice.PrincipalID, "--scopes", "llm:model:mock-responses,llm:surface:local-responses:*")
	begin(t, e.stack.APIURL, alice.Token)
	return e, alice.Token
}

func begin(t *testing.T, server, token string) (first string) {
	t.Helper()
	status, first := converse(t, server, token, "")
	if status != http.StatusOK || first == "" {
		t.Fatalf("first turn at %s: %d %q", server, status, first)
	}
	return first
}

func goesOn(t *testing.T, server, token, first string) {
	t.Helper()
	if status, _ := converse(t, server, token, first); status != http.StatusOK {
		t.Fatalf("next turn at %s: %d", server, status)
	}
}

// converse sends one turn of a conversation, the first one if previous is empty,
// and returns the ID of the stored answer.
func converse(t *testing.T, server, token, previous string) (status int, id string) {
	t.Helper()
	turn := map[string]any{"model": "mock-responses", "input": "hi", "stream": true}
	if previous != "" {
		turn["previous_response_id"] = previous
	}
	body, _ := json.Marshal(turn)
	req, err := http.NewRequest("POST", server+"/ap/local/v1/responses", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range sseData(string(answer)) {
		var event struct {
			Type     string `json:"type"`
			Response struct {
				ID string `json:"id"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &event) == nil && event.Type == "response.completed" {
			id = event.Response.ID
		}
	}
	return resp.StatusCode, id
}

// saveSurface saves a surface as it is, through one API process.
func saveSurface(e *env, server, id string) {
	e.t.Helper()
	on := []string{"AIPLEX_URL=" + server, "AIPLEX_TOKEN=" + e.stack.Token}
	spec := e.cliEnv(on, "llm", "surfaces", "get", id, "-o", "yaml")
	if spec.Code != 0 {
		e.t.Fatal(spec)
	}
	if r := e.cliEnv(on, "llm", "surfaces", "apply", "-f", writeFile(e.t, id+".yaml", spec.Out)); r.Code != 0 {
		e.t.Fatal(r)
	}
}
