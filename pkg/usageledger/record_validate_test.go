package usageledger

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// TestRecordValidateRefusesEachCheck pins the refusal and its exact message for
// every check on the record validation path that the validate fast path touches.
// Each case breaks one field and must fail with ErrInvalid and that message.
func TestRecordValidateRefusesEachCheck(t *testing.T) {
	tags := make(map[string]string, MaxTags+1)
	for i := range MaxTags + 1 {
		tags["k"+strconv.Itoa(i)] = "v"
	}
	attrs := make(map[string]string, MaxReportedAttributes+1)
	for i := range MaxReportedAttributes + 1 {
		attrs["k"+strconv.Itoa(i)] = "v"
	}
	auditRules := make([]string, 17)
	for i := range auditRules {
		auditRules[i] = "r"
	}
	cases := []struct {
		name   string
		mutate func(*Record)
		want   string
	}{
		{"empty id", func(r *Record) { r.ID = "" }, "id required"},
		{"empty tenant", func(r *Record) { r.TenantID = "" }, "tenant_id required"},
		{"control text in provider", func(r *Record) { r.Provider = "a\x01b" }, "provider is not bounded printable text"},
		{"invalid utf8 in model", func(r *Record) { r.ModelID = "\xff" }, "model_id is not bounded printable text"},
		{"policy id too long", func(r *Record) { r.PolicyID = strings.Repeat("x", 129) }, "policy_id is bounded to 128 bytes"},
		{"policy rule too long", func(r *Record) { r.PolicyRule = strings.Repeat("x", 129) }, "policy_rule is bounded to 128 bytes"},
		{"too many audit rules", func(r *Record) { r.AuditPolicyRules = auditRules }, "audit_policy_rules is bounded to 16 entries"},
		{"empty audit rule", func(r *Record) { r.AuditPolicyRules = []string{""} }, "audit_policy_rules entries are bounded printable text"},
		{"long audit rule", func(r *Record) { r.AuditPolicyRules = []string{strings.Repeat("x", 257)} }, "audit_policy_rules entries are bounded printable text"},
		{"control text in harness", func(r *Record) { r.Harness = "a\tb" }, "harness is not bounded printable text"},
		{"too many reported attributes", func(r *Record) { r.ReportedAttributes = attrs }, fmt.Sprintf("reported_attributes is bounded to %d entries", MaxReportedAttributes)},
		{"bad reported attribute key", func(r *Record) { r.ReportedAttributes = map[string]string{"Bad": "v"} }, "reported_attributes entries need a lowercase key and bounded printable text"},
		{"too many tags", func(r *Record) { r.Tags = tags }, fmt.Sprintf("tags is bounded to %d entries", MaxTags)},
		{"bad tag key", func(r *Record) { r.Tags = map[string]string{"1bad": "v"} }, fmt.Sprintf("tags entries need a key of [a-z][a-z0-9_.-]{0,31} and a value of up to %d characters of [A-Za-z0-9_.:/@+() -]", MaxTagValueLength)},
		{"negative generated images", func(r *Record) { r.Usage = &Usage{UnitUsage: UnitUsage{GeneratedImages: Int64(-1)}} }, fmt.Sprintf("usage counter %s is negative", CounterGeneratedImages)},
		{"negative audio milliseconds", func(r *Record) { r.Usage = &Usage{UnitUsage: UnitUsage{AudioInputMilliseconds: Int64(-1)}} }, fmt.Sprintf("usage counter %s is negative", CounterAudioInputMilliseconds)},
		{"negative cache subset", func(r *Record) { r.Usage = &Usage{UnitUsage: UnitUsage{CacheWrite30mTokens: Int64(-1)}} }, fmt.Sprintf("usage counter %s is negative", CounterCacheWrite30m)},
		{"over max cache subset", func(r *Record) {
			r.Usage = &Usage{UnitUsage: UnitUsage{CacheWrite12hTokens: Int64(MaxRecordTokens + 1)}}
		}, fmt.Sprintf("usage counter %s exceeds max record tokens (%d)", CounterCacheWrite12h, MaxRecordTokens)},
		{"over max output modality", func(r *Record) {
			r.Usage = &Usage{UnitUsage: UnitUsage{OutputImageTokens: Int64(MaxRecordTokens + 1)}}
		}, fmt.Sprintf("usage counter %s exceeds max record tokens (%d)", CounterOutputImageTokens, MaxRecordTokens)},
		{"leading zero cost amount", func(r *Record) { r.Cost = Cost{Basis: BasisEstimated, Currency: "USD", Amount: "01"} }, "cost amount must be a nonnegative decimal integer"},
		{"signed cost amount", func(r *Record) { r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "+1"} }, "cost amount must be a nonnegative decimal integer"},
		{"empty settled cost amount", func(r *Record) { r.Cost = Cost{Basis: BasisSettled, Currency: "USD"} }, "cost amount must be a nonnegative decimal integer"},
		{"gross amount below net without exact", func(r *Record) {
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "10", GrossAmount: "5"}
		}, "cost gross_amount must not be less than net amount"},
		{"gross exact alone", func(r *Record) {
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "10", GrossExact: "9/2"}
		}, "cost gross_exact requires gross_amount"},
		{"discount basis points alone", func(r *Record) {
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "10", DiscountBasisPoints: 100}
		}, "cost discount_basis_points must be between 1 and 10000 with gross_amount"},
		{"discount id alone", func(r *Record) {
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "10", DiscountID: "d"}
		}, "cost discount_id requires bounded printable text and gross_amount"},
		{"unit counter above token bound stays valid", func(r *Record) {
			r.Usage = &Usage{UnitUsage: UnitUsage{VoiceSessionMilliseconds: Int64(MaxRecordTokens + 1)}}
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := record("t", "a", base)
			tc.mutate(&r)
			err := r.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("expected valid unit counter, got %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ErrInvalid, got %v", err)
			}
			if got := err.Error(); got != ErrInvalid.Error()+": "+tc.want {
				t.Fatalf("message = %q, want %q", got, ErrInvalid.Error()+": "+tc.want)
			}
		})
	}
}
