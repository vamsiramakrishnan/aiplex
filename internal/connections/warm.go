package connections

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
)

const (
	warmLimit    = 5 * time.Second // for everything together
	warmMost     = 32              // identities, and as many origins
	warmParallel = 8
)

// Warm fetches the first token of each identity that needs no caller and opens a
// connection to each origin of all identities, so that the first calls find both. A
// failure is only logged: the call that needs the token or the connection tries again,
// and an upstream that is down must not keep the process from starting.
func (r *Runtime) Warm(ctx context.Context) {
	if r.Streaming == nil {
		return // no origin is approved, so no call can go out
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, warmLimit)
	defer cancel()

	identities, origins := r.warmTargets()
	var tokens, connections atomic.Int32
	var tasks errgroup.Group
	tasks.SetLimit(warmParallel)
	for _, id := range identities {
		tasks.Go(func() error {
			if err := r.warmToken(ctx, id); err != nil {
				log.Warn().Err(err).Str("tenant", id.TenantID).Str("identity", id.ID).Msg("upstream warm-up got no token")
			} else {
				tokens.Add(1)
			}
			return nil
		})
	}
	for _, origin := range origins {
		tasks.Go(func() error {
			if err := r.warmConnection(ctx, origin); err != nil {
				log.Warn().Err(err).Str("origin", origin).Msg("upstream warm-up got no connection")
			} else {
				connections.Add(1)
			}
			return nil
		})
	}
	_ = tasks.Wait()
	log.Info().
		Int("identities", len(identities)).
		Int32("tokens_ready", tokens.Load()).
		Int("origins", len(origins)).
		Int32("connections_ready", connections.Load()).
		Int64("elapsed_ms", time.Since(start).Milliseconds()).
		Msg("upstream warm-up finished")
}

// warmTargets returns the identities whose first token AIPlex can fetch, and the
// origins that calls may reach. A connection carries no credential, so the origin of an
// identity that needs a caller is among them.
func (r *Runtime) warmTargets() (identities []Identity, origins []string) {
	for _, id := range r.Config.Identities {
		if needsNoCaller(id) && len(identities) < warmMost {
			identities = append(identities, id)
		}
		for _, origin := range id.AllowedOrigins {
			origin = strings.TrimSuffix(origin, "/")
			if len(origins) == warmMost || slices.Contains(origins, origin) ||
				r.CheckDestination(id.TenantID, id.ID, origin) != nil || r.Policy.ValidateURL(origin) != nil {
				continue
			}
			origins = append(origins, origin)
		}
	}
	return identities, origins
}

// needsNoCaller reports whether AIPlex can fetch and keep the credential of an
// identity on its own. A token from the environment is there already.
func needsNoCaller(id Identity) bool {
	switch id.Type {
	case "gcp-adc", "gcp-sa-impersonation", "azure-default":
		return true
	case "gcp-wif-sts", "azure-wif", "aws-sts-web-identity":
		return id.SubjectTokenSource != "inbound_jwt"
	}
	return false
}

// warmToken puts the credential of an identity into the cache that calls use. Google's
// client does not take the context, so this stops waiting for it when the time is up.
func (r *Runtime) warmToken(ctx context.Context, id Identity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		var err error
		if id.Type == "aws-sts-web-identity" {
			_, _, err = r.AWSCredentials(ctx, id.TenantID, id.ID)
		} else {
			_, err = r.Token(ctx, id.TenantID, id.ID)
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// warmConnection leaves a connection in the pool that calls use. The request carries
// no credential, and any answer will do.
func (r *Runtime) warmConnection(ctx context.Context, origin string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, origin+"/", nil)
	if err != nil {
		return err
	}
	resp, err := r.Streaming.Do(req)
	if err != nil {
		return errors.Unwrap(err) // without the URL, which the log line has
	}
	return resp.Body.Close()
}
