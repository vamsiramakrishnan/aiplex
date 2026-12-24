package otlpingest

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

type collector func(*http.Request) (*http.Response, error)

func (c collector) RoundTrip(r *http.Request) (*http.Response, error) { return c(r) }

func TestForwarderShutdownSendsWhatIsQueued(t *testing.T) {
	const queued, limit = 10, 3 * time.Second
	for _, tc := range []struct {
		name         string
		answersAfter time.Duration
		sent         int
		closedAfter  time.Duration
	}{
		{"collector in good health", 0, queued, 0},
		{"slow collector", 500 * time.Millisecond, queued, 2500 * time.Millisecond},
		{"collector that never answers", time.Hour, 0, limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				results := map[bool]int{}
				f, err := NewForwarderFromConfig(ForwarderConfig{
					Enabled: true, BaseEndpoint: "http://collector.test",
					Client: &http.Client{Transport: collector(func(r *http.Request) (*http.Response, error) {
						select {
						case <-time.After(tc.answersAfter):
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					})},
					OnResult: func(_ Signal, ok bool) {
						mu.Lock()
						defer mu.Unlock()
						results[ok]++
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				for range queued {
					if !f.Forward(testSender, SignalLogs, &collogs.ExportLogsServiceRequest{}) {
						t.Fatal("not queued")
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				f.Shutdown(ctx)
				if bubble.Elapsed() != tc.closedAfter || results[true] != tc.sent || results[false] != queued-tc.sent {
					t.Fatalf("closed after %v, %d sent and %d reported as failed", bubble.Elapsed(), results[true], results[false])
				}
			})
		})
	}
}
