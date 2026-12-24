package main

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// pacedClient is the client of a command that sends many requests. The rate
// limit of the API is its pace and not a failure.
func pacedClient(cmd *cobra.Command) *aiplex.Client {
	c := newClient()
	c.HTTPClient = &http.Client{
		CheckRedirect: c.HTTPClient.CheckRedirect,
		Transport:     pacedTransport{cmd: cmd, client: c.HTTPClient},
	}
	return c
}

// waitForRateLimit is replaced in tests.
var waitForRateLimit = retry.Sleep

// pacedTransport repeats a request that was refused with 429. A write can be
// repeated too, because the API counts a request before it handles it.
type pacedTransport struct {
	cmd    *cobra.Command
	client *http.Client // its timeout is for one attempt, without the pauses
}

func (p pacedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	for {
		resp, err := p.client.Do(r)
		var failed *url.Error
		if errors.As(err, &failed) {
			return nil, failed.Err // the caller names the request itself
		}
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		_ = resp.Body.Close()
		wait, _, _ := retry.FromHeader(resp.Header, time.Now(), 0)
		wait = max(wait, time.Second)
		p.cmd.PrintErrf("The API's rate limit is reached. Waiting %s.\n", wait.Round(time.Second))
		if err := waitForRateLimit(r.Context(), wait); err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		if r.GetBody != nil {
			if r.Body, err = r.GetBody(); err != nil {
				return nil, err
			}
		}
	}
}
