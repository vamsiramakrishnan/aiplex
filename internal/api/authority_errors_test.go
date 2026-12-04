package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// An admitted quota hold must report the actual authority failure and remain
// recoverable as undispatched. An outage is not permission revocation.
func TestQuotaDispatchPreservesHostAuthorityFailures(t *testing.T) {
	for _, failure := range []*execution.StatusError{
		{Status: http.StatusServiceUnavailable, Code: "AUTHORIZATION_UNAVAILABLE", Message: "current execution authority is unavailable"},
		{Status: http.StatusForbidden, Code: "AUTHORIZATION_CHANGED", Message: "execution authority changed"},
		{Status: http.StatusForbidden, Code: "TENANT_SUSPENDED", Message: "tenant is suspended"},
		{Status: http.StatusConflict, Code: "TENANT_CHANGED", Message: "tenant directory changed"},
	} {
		t.Run(failure.Code, func(t *testing.T) {
			f := quotaHostTestNew(t)
			identity := quotaHostTestIdentity(t, f.now, nil)
			r, in := quotaHostTestInvocation(identity, "authority-error", `{}`)
			in.Reauthorize = func(context.Context) error { return failure }
			lease, err := f.host.Prepare(r.Context(), r, in)
			if err != nil {
				t.Fatal(err)
			}
			err = lease.BeforeDispatch(r.Context())
			got := quotaHostTestStatus(t, err, failure.Status)
			if got.Code != failure.Code {
				t.Fatalf("host authority code was masked: %s", got.Code)
			}
			if err := lease.Abort(r.Context()); err != nil {
				t.Fatalf("authority failure prevented known-undispatched cleanup: %v", err)
			}
		})
	}
}
