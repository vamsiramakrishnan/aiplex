package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func whoamiCmd() *cobra.Command {
	var server bool
	command := &cobra.Command{
		Use:   "whoami",
		Short: "Show which API and identity the CLI is using, and your roles",
		Long: `Shows where the CLI sends requests and with which token (and where each came
from: a flag, AIPLEX_URL / AIPLEX_TOKEN, or the context), then asks the API who
that token is: the principal (its canonical ID, with the email or name as a
label), the delegated actor and the OAuth client when the token names them,
the tenant the request resolved to, and the groups, roles and grants.

--server (or -o json|yaml) prints only the API's answer, for scripts. It keeps
every field the API returned, including ones this CLI version does not show.`,
		Example: `  aiplex whoami
  aiplex whoami --server -o json
  aiplex --context prod whoami`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if server || machineOutput() {
				identity, err := newClient().GetIdentity(cmd.Context())
				if err != nil {
					return fmt.Errorf("whoami: %w", err)
				}
				if output == "yaml" {
					return writeYAMLViaJSON(cmd.OutOrStdout(), identity)
				}
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(identity)
			}
			t := resolveTarget()
			out := cmd.OutOrStdout()
			ctxName := t.Context
			if ctxName == "" {
				ctxName = "(none)"
			}
			fmt.Fprintf(out, "Context:      %s\n", ctxName)
			fmt.Fprintf(out, "API:          %s  (from %s)\n", t.URL, t.URLSource)
			switch {
			case t.Token == "":
				fmt.Fprintln(out, "Token:        none")
			default:
				line := "from " + t.TokenSource
				if exp, ok := jwtExpiry(t.Token); ok {
					if time.Now().After(exp) {
						line += ", expired " + relTimeFrom(exp, time.Now())
					} else {
						line += ", expires " + relTimeFrom(exp, time.Now())
					}
				}
				fmt.Fprintf(out, "Token:        %s\n", line)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			identity, err := newClient().GetIdentity(ctx)
			if err != nil {
				ce := explain(cmd, nil, err)
				fmt.Fprintf(out, "Principal:    unknown (%s)\n", ce.msg)
				for _, h := range ce.hints {
					fmt.Fprintln(out, "  "+h)
				}
				if ce.code == exitAuth && t.Token == "" {
					// Not signed in is an answer, not a failure.
					return nil
				}
				return &cliError{msg: "could not confirm your identity with the API", code: ce.code, err: err}
			}
			printWhoamiIdentity(out, identity)
			return nil
		},
	}
	command.Flags().BoolVar(&server, "server", false, "Print only the API's whoami answer, with every field it returned (identity, tenant, roles, grants)")
	return command
}

// printWhoamiIdentity writes one labeled line per fact of the whoami answer.
// The principal ID is the identifier; email, display name and subject are
// labels of it. The actor and OAuth client lines appear only when the token
// names them. A fact the API did not report is shown as unknown or as not
// reported, never as an empty value.
func printWhoamiIdentity(out io.Writer, access aiplex.IdentityAccess) {
	id := access.Identity
	delegated := id.ActorID != "" || id.ActorSubject != ""
	if id.PrincipalID == "" && id.Email == "" && id.Subject == "" {
		fmt.Fprintln(out, "Principal:    anonymous (this API admits unauthenticated requests: development mode)")
	} else {
		principal := id.PrincipalID
		if principal == "" {
			principal = "unknown (the API did not return a principal ID)"
		}
		label := firstNonEmpty(id.Email, id.DisplayName, id.Subject)
		if label != "" {
			principal += "  (" + label + ")"
		}
		fmt.Fprintf(out, "Principal:    %s\n", principal)
		if id.Subject != "" && id.Subject != label {
			fmt.Fprintf(out, "Subject:      %s\n", id.Subject)
		}
	}
	if delegated {
		actor := id.ActorID
		if actor == "" {
			actor = "unknown ID"
		}
		note := "acting for the principal"
		if id.ActorSubject != "" {
			note = "subject " + id.ActorSubject + ", " + note
		}
		fmt.Fprintf(out, "Actor:        %s  (%s)\n", actor, note)
	}
	if id.AuthorizedParty != "" {
		fmt.Fprintf(out, "OAuth client: %s\n", id.AuthorizedParty)
	}
	tenant := access.TenantID
	if tenant == "" {
		if access.TenantUnresolvedReason != "" {
			tenant = "unknown (" + formatTenantUnresolvedReason(access.TenantUnresolvedReason) + ")"
		} else {
			tenant = "unknown (the API did not report one for this request)"
		}
	}
	var about []string
	switch {
	case access.HomeTenant == "":
	case access.HomeTenant == access.TenantID:
		about = append(about, "the home tenant")
	default:
		about = append(about, "home tenant: "+access.HomeTenant)
	}
	if access.TenancyMode != "" {
		about = append(about, "tenancy: "+access.TenancyMode)
	}
	if len(about) > 0 {
		tenant += "  (" + strings.Join(about, "; ") + ")"
	}
	fmt.Fprintf(out, "Tenant:       %s\n", tenant)
	switch {
	case len(id.Groups) > 0:
		fmt.Fprintf(out, "Groups:       %s\n", strings.Join(id.Groups, ", "))
	case id.GroupsKnown != nil && !*id.GroupsKnown:
		_, _ = fmt.Fprintln(out, "Groups:       unknown (group membership was not verified for this token)")
	case id.GroupsKnown != nil && *id.GroupsKnown:
		_, _ = fmt.Fprintln(out, "Groups:       none (verified empty)")
	default:
		fmt.Fprintln(out, "Groups:       none reported")
	}
	if access.TokenExpiresAt != nil && !access.TokenExpiresAt.IsZero() {
		_, _ = fmt.Fprintf(out, "Token expiry: %s\n", formatVerifiedTokenExpiry(*access.TokenExpiresAt, time.Now()))
	}
	roles := "none"
	if len(access.Roles) > 0 {
		roles = strings.Join(access.Roles, ", ")
	} else if delegated {
		roles += " (a delegated actor does not inherit the principal's roles)"
	}
	fmt.Fprintf(out, "Roles:        %s\n", roles)
	// scopes is what this request may use. group_scopes are the principal's
	// group grants before a delegated actor's ceiling is applied, so they are
	// not shown as the caller's grants.
	if len(access.Scopes) > 0 {
		fmt.Fprintf(out, "Grants:       %s\n", strings.Join(dedupe(access.Scopes), " "))
	} else {
		fmt.Fprintln(out, "Grants:       none")
	}
}

func formatTenantUnresolvedReason(reason string) string {
	switch reason {
	case "ambiguous_grants":
		return "ambiguous tenant grants: ambiguous_grants"
	case "no_binding":
		return "no tenant binding: no_binding"
	default:
		return reason
	}
}

func formatVerifiedTokenExpiry(exp, now time.Time) string {
	exp = exp.UTC()
	when := exp.Format(time.RFC3339)
	if now.After(exp) {
		return when + " (expired " + relTimeFrom(exp, now) + "; verified by API)"
	}
	return when + " (expires " + relTimeFrom(exp, now) + "; verified by API)"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
