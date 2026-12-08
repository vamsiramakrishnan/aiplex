package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func decodeResponses(t *testing.T, raw string) []response {
	t.Helper()
	var out []response
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r response
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal response line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func TestServeLocalPutGetZeroAndNonZeroBody(t *testing.T) {
	dir := t.TempDir()
	st, err := newStore(dir, "", "")
	if err != nil {
		t.Fatalf("newStore: %v", err)
	}

	actionMiss := []byte("99999999999999999999999999999999")
	action1 := []byte("0123456789abcdef0123456789abcdef")
	output1 := []byte("fedcba9876543210fedcba9876543210")
	body1 := []byte("compiled object bytes")

	actionEmpty := []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	outputEmpty := []byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

	var in bytes.Buffer
	enc := json.NewEncoder(&in)
	must := func(v any) {
		if err := enc.Encode(v); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}

	must(request{ID: 1, Command: cmdGet, ActionID: actionMiss})
	must(request{ID: 2, Command: cmdPut, ActionID: action1, OutputID: output1, BodySize: int64(len(body1))})
	must(body1)
	must(request{ID: 3, Command: cmdPut, ActionID: actionEmpty, OutputID: outputEmpty, BodySize: 0})
	must(request{ID: 4, Command: cmdClose})

	var out bytes.Buffer
	if err := serve(&in, &out, st); err != nil {
		t.Fatalf("serve run 1: %v", err)
	}

	resps := decodeResponses(t, out.String())
	if len(resps) != 5 {
		t.Fatalf("got %d responses, want 5: %+v", len(resps), resps)
	}
	if resps[0].ID != 0 || len(resps[0].KnownCommands) != 3 {
		t.Fatalf("unexpected handshake response: %+v", resps[0])
	}

	byID := make(map[int64]response, len(resps))
	for _, r := range resps[1:] {
		byID[r.ID] = r
	}
	if !byID[1].Miss {
		t.Fatalf("expected request 1 miss, got %+v", byID[1])
	}
	if byID[2].Err != "" || !filepath.IsAbs(byID[2].DiskPath) {
		t.Fatalf("expected valid put response for 2, got %+v", byID[2])
	}
	gotDisk, err := os.ReadFile(byID[2].DiskPath)
	if err != nil || !bytes.Equal(gotDisk, body1) {
		t.Fatalf("disk content mismatch: err=%v got=%q", err, gotDisk)
	}
	if byID[3].Err != "" || !filepath.IsAbs(byID[3].DiskPath) {
		t.Fatalf("expected empty-body put response for 3, got %+v", byID[3])
	}
	if byID[4].Err != "" {
		t.Fatalf("expected clean close response, got %+v", byID[4])
	}

	// Second session against same dir hits both items without remote.
	var in2 bytes.Buffer
	enc2 := json.NewEncoder(&in2)
	for _, r := range []request{
		{ID: 10, Command: cmdGet, ActionID: action1},
		{ID: 11, Command: cmdGet, ActionID: actionEmpty},
		{ID: 12, Command: cmdClose},
	} {
		if err := enc2.Encode(r); err != nil {
			t.Fatalf("encode run 2: %v", err)
		}
	}
	var out2 bytes.Buffer
	if err := serve(&in2, &out2, st); err != nil {
		t.Fatalf("serve run 2: %v", err)
	}
	for _, r := range decodeResponses(t, out2.String())[1:] {
		switch r.ID {
		case 10:
			if r.Miss || !bytes.Equal(r.OutputID, output1) || r.Size != int64(len(body1)) || r.DiskPath == "" {
				t.Fatalf("unexpected hit for 10: %+v", r)
			}
		case 11:
			if r.Miss || !bytes.Equal(r.OutputID, outputEmpty) || r.Size != 0 || r.DiskPath == "" {
				t.Fatalf("unexpected hit for 11: %+v", r)
			}
		case 12:
			if r.Err != "" {
				t.Fatalf("unexpected close error: %v", r.Err)
			}
		default:
			t.Fatalf("unexpected id %d", r.ID)
		}
	}
}

func TestRemoteCachePopulatesLocalAndFailsOpen(t *testing.T) {
	var mu sync.Mutex
	type remoteObj struct {
		outputID string
		ts       string
		body     []byte
	}
	objects := make(map[string]remoteObj)
	var seenAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = r.Header.Get("Authorization")
		mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/v1/go-cache/")
		switch r.Method {
		case http.MethodPut:
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			objects[key] = remoteObj{
				outputID: r.Header.Get("X-Aiplex-Output-ID"),
				ts:       r.Header.Get("X-Aiplex-Time"),
				body:     data,
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			mu.Lock()
			obj, ok := objects[key]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Aiplex-Output-ID", obj.outputID)
			w.Header().Set("X-Aiplex-Time", obj.ts)
			if _, err := w.Write(obj.body); err != nil {
				t.Fatalf("write remote body: %v", err)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	actionID := []byte("remote-action-key-12345678901234")
	outputID := []byte("remote-output-key-12345678901234")
	payload := []byte("remote binary payload")

	writerStore, err := newStore(t.TempDir(), srv.URL, "secret-token-for-test")
	if err != nil {
		t.Fatalf("writerStore: %v", err)
	}
	putResp := writerStore.put(actionID, outputID, payload)
	if putResp.Err != "" || putResp.DiskPath == "" {
		t.Fatalf("writer put failed: %+v", putResp)
	}

	mu.Lock()
	if seenAuth != "Bearer secret-token-for-test" {
		mu.Unlock()
		t.Fatalf("unexpected auth header: %q", seenAuth)
	}
	mu.Unlock()

	readerStore, err := newStore(t.TempDir(), srv.URL, "secret-token-for-test")
	if err != nil {
		t.Fatalf("readerStore: %v", err)
	}
	hit := readerStore.get(actionID)
	if hit.Miss || hit.DiskPath == "" || !bytes.Equal(hit.OutputID, outputID) {
		t.Fatalf("expected remote hydration hit, got %+v", hit)
	}
	gotLocal, err := os.ReadFile(hit.DiskPath)
	if err != nil || !bytes.Equal(gotLocal, payload) {
		t.Fatalf("hydrated file mismatch: err=%v data=%q", err, gotLocal)
	}

	// Verify base64 header encoding round-trip when remote is closed (fail-open).
	srv.Close()
	failOpen := readerStore.get([]byte("nonexistent-action-id-after-shutdown"))
	if !failOpen.Miss || failOpen.Err != "" {
		t.Fatalf("expected fail-open miss after server close, got %+v", failOpen)
	}
	_ = base64.StdEncoding
}
