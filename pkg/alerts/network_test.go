package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

// The tests of deliveries run in synctest bubbles, in fake time, with webhooks
// that live in memory. Hours of retries take no time there, and "no further
// request" is certain instead of likely.

type hit struct {
	id, event, severity string
	raised              time.Time // the alert's timestamp
	at                  time.Duration
}

// receiver is a webhook's endpoint. It records what it gets and answers 200, or
// what answer writes.
type receiver struct {
	answer func(n int, h hit, w http.ResponseWriter)
	mu     sync.Mutex
	hits   []hit
}

func (r *receiver) got() []hit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]hit(nil), r.hits...)
}

func (r *receiver) answers(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = func(_ int, _ hit, w http.ResponseWriter) { w.WriteHeader(status) }
}

func (r *receiver) receive(req *http.Request) (*http.Response, error) {
	var ev Event
	raw, _ := io.ReadAll(req.Body)
	_ = json.Unmarshal(raw, &ev)
	h := hit{id: req.Header.Get("X-Aiplex-Delivery"), event: req.Header.Get("X-Aiplex-Event"), severity: ev.Severity, raised: ev.Timestamp, at: bubble.Elapsed()}
	r.mu.Lock()
	r.hits = append(r.hits, h)
	n, answer := len(r.hits), r.answer
	r.mu.Unlock()
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		if answer != nil {
			answer(n, h, w)
		}
	}()
	select {
	case <-done:
		return w.Result(), nil
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
}

// network maps the hosts of webhook URLs to receivers.
type network map[string]*receiver

func (n network) RoundTrip(req *http.Request) (*http.Response, error) {
	return n[req.URL.Host].receive(req)
}

// dispatcher sends to the receivers of the network.
func (n network) dispatcher(list WebhookLister) *Dispatcher {
	d := NewDispatcher(list, nil, false)
	d.client = &http.Client{Transport: n}
	return d
}

func hook(id, host string) WebhookSpec {
	return WebhookSpec{ID: id, Enabled: true, Format: FormatGeneric, URL: "https://" + host + "/", Events: AllEventTypes()}
}

func fixed(hooks ...WebhookSpec) WebhookLister {
	return func(context.Context, string) ([]WebhookSpec, error) { return hooks, nil }
}

func alert(id, severity string) Event {
	return Event{ID: id, Type: EventPolicyDenial, TenantID: "acme", Severity: severity, Title: "Denied", Summary: "Denied", ResourceKind: "model", ResourceID: id, Reason: "no_rule"}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}
