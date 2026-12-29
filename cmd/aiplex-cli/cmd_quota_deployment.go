package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// quotaDeploymentCmd writes the quota file every replica mounts as
// AIPLEX_QUOTA_FILE, from the server's plan for the saved resources.
func quotaDeploymentCmd() *cobra.Command {
	var from, out string
	var concurrency int
	cmd := &cobra.Command{
		Use:   "deployment-file",
		Args:  cobra.NoArgs,
		Short: "Write the quota file for every saved model surface, tool and agent connection",
		Long: `Write the quota file (AIPLEX_QUOTA_FILE) from the server's plan: the next policy revision and a
request-count binding for every operation of the tenant's saved model surfaces, tool connections and
agent connections. Bindings already configured for an operation are kept as they are. Price books are
rendered from the saved model prices for the bindings they can price exactly; the models they cannot
price are listed, with the reason, and their cost stays unknown. The server checks
the result the way a replica does at boot; nothing is written if it does not pass. Nothing is activated:
mount the file on every replica and restart them.

With --from, the rest of the current quota file (other tenants, actors, scheduling, provider limits) is
kept and only this tenant's policy and bindings are replaced.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plan, err := newClient().GetQuotaDeploymentPlan(cmd.Context(), concurrency)
			if err != nil {
				return err
			}
			report := cmd.ErrOrStderr()
			for _, w := range plan.Warnings {
				_, _ = fmt.Fprintln(report, "Warning: "+w)
			}
			if !plan.Validation.Valid {
				return fmt.Errorf("the planned quota deployment does not validate (%s): %s; nothing written", plan.Validation.Validator, plan.Validation.Error)
			}
			var base []byte
			if from != "" {
				if base, err = readQuotaFileBytes(from); err != nil {
					return err
				}
			}
			doc, err := quotaDeploymentFile(base, plan)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = cmd.OutOrStdout().Write(doc)
			} else {
				err = os.WriteFile(out, doc, 0o644)
			}
			if err != nil {
				return err
			}
			ref := plan.Validation.Reference
			_, _ = fmt.Fprintf(report, "Policy %s revision %d (%s). Bindings: %d generated, %d kept", ref.ID, ref.Revision, ref.Digest, plan.Generated, plan.Kept)
			if len(plan.Dropped) > 0 {
				_, _ = fmt.Fprintf(report, ", %d dropped for removed resources (%s)", len(plan.Dropped), strings.Join(plan.Dropped, ", "))
			}
			_, _ = fmt.Fprintln(report, ".")
			_, _ = fmt.Fprintf(report, "Price books from saved prices: %d. Unpriced models: %d", len(plan.PriceBooks), len(plan.Unpriced))
			for i, u := range plan.Unpriced {
				if i == 3 {
					_, _ = fmt.Fprintf(report, "; and %d more (see unpriced in the plan)", len(plan.Unpriced)-i)
					break
				}
				sep := "; "
				if i == 0 {
					sep = ": "
				}
				_, _ = fmt.Fprintf(report, "%s%s %s (%s)", sep, u.Resource, u.Model, u.Reason)
			}
			_, _ = fmt.Fprintln(report, ".")
			_, _ = fmt.Fprintln(report, "Next: mount the file as AIPLEX_QUOTA_FILE on every replica, with quotaplex in AIPLEX_MODULES, and restart them.")
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "Current quota file: keep its other sections and tenants")
	cmd.Flags().StringVar(&out, "out", "-", "Write the quota file here (- for stdout)")
	cmd.Flags().IntVar(&concurrency, "concurrency", 0, "In a first policy, the most concurrent calls across the tenant (default 64)")
	return cmd
}

func readQuotaFileBytes(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return nil, fmt.Errorf("quota file exceeds its 4MiB bound")
	}
	return raw, nil
}

// quotaDeploymentFile merges the plan into a quota file. Sections it does
// not own are carried over byte for byte as JSON values.
func quotaDeploymentFile(base []byte, plan *aiplex.QuotaDeploymentPlan) ([]byte, error) {
	doc := map[string]json.RawMessage{}
	host := map[string]json.RawMessage{}
	var tenants, bindings []json.RawMessage
	if len(base) > 0 {
		d := json.NewDecoder(bytes.NewReader(base))
		if err := d.Decode(&doc); err != nil {
			return nil, fmt.Errorf("invalid quota file: %w", err)
		}
		var version string
		if json.Unmarshal(doc["version"], &version) != nil || version != "v1" {
			return nil, fmt.Errorf("quota file version must be v1")
		}
		if raw, ok := doc["host"]; ok {
			if err := json.Unmarshal(raw, &host); err != nil {
				return nil, fmt.Errorf("invalid quota file host: %w", err)
			}
		}
		if raw, ok := host["tenants"]; ok && json.Unmarshal(raw, &tenants) != nil {
			return nil, fmt.Errorf("invalid quota file host.tenants")
		}
		if raw, ok := host["bindings"]; ok && json.Unmarshal(raw, &bindings) != nil {
			return nil, fmt.Errorf("invalid quota file host.bindings")
		}
	}
	tenantOf := func(raw json.RawMessage, path ...string) string {
		var v map[string]json.RawMessage
		for _, key := range path {
			if json.Unmarshal(raw, &v) != nil {
				return ""
			}
			raw = v[key]
		}
		var id string
		_ = json.Unmarshal(raw, &id)
		return id
	}
	entry := map[string]json.RawMessage{}
	keptTenants := []json.RawMessage{}
	for _, t := range tenants {
		if tenantOf(t, "policy", "tenant_id") == plan.TenantID {
			_ = json.Unmarshal(t, &entry) // keep the tenant's other settings
			continue
		}
		keptTenants = append(keptTenants, t)
	}
	entry["policy"] = plan.Policy
	entry["activate"] = json.RawMessage("true")
	delete(entry, "expected_digest")
	if plan.ExpectedDigest != "" {
		raw, _ := json.Marshal(plan.ExpectedDigest)
		entry["expected_digest"] = raw
	}
	rawEntry, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	keptBindings := []json.RawMessage{}
	for _, b := range bindings {
		if tenantOf(b, "tenant_id") != plan.TenantID {
			keptBindings = append(keptBindings, b)
		}
	}
	keptBindings = append(keptBindings, plan.Bindings...)
	if host["tenants"], err = json.Marshal(append(keptTenants, rawEntry)); err != nil {
		return nil, err
	}
	if host["bindings"], err = json.Marshal(keptBindings); err != nil {
		return nil, err
	}
	if _, ok := host["max_membership_age"]; !ok {
		host["max_membership_age"], _ = json.Marshal(plan.MaxMembershipAge)
	}
	doc["version"] = json.RawMessage(`"v1"`)
	if doc["host"], err = json.Marshal(host); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if err = json.Indent(&buf, enc, "", "  "); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
