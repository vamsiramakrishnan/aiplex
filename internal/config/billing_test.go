package config

import (
	"context"
	"strings"
	"testing"
)

func TestBillingSettingsAreNormalizedOrRefused(t *testing.T) {
	t.Setenv("AIPLEX_BILLING_ACCOUNT", "billingAccounts/aaaaaa-bbbbbb-cccccc")
	t.Setenv("AIPLEX_BILLING_EXPORT_TABLE", "billing-project.billing_export.gcp_billing_export_v1_X")
	t.Setenv("AIPLEX_BILLING_SERVICE", "services/c7e2-9256-1c43")
	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingAccount != "AAAAAA-BBBBBB-CCCCCC" || cfg.BillingService != "C7E2-9256-1C43" || cfg.BillingExportTable != "billing-project.billing_export.gcp_billing_export_v1_X" {
		t.Fatalf("normalized: %q %q %q", cfg.BillingAccount, cfg.BillingService, cfg.BillingExportTable)
	}
	for name, want := range map[string]string{
		"AIPLEX_BILLING_ACCOUNT":           "012345",
		"AIPLEX_BILLING_EXPORT_TABLE":      "project.dataset.table$20260101",
		"AIPLEX_BILLING_SERVICE":           `C7E2-9256-1C43" OR true`,
		"AIPLEX_BILLING_JOB_PROJECT":       "Not_A_Project",
		"AIPLEX_BILLING_PRICING_ENDPOINT":  "http://pricing.example.com",
		"AIPLEX_BILLING_BIGQUERY_ENDPOINT": "https://bq.example.com/?x=1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, want)
			if _, err := Load(context.Background()); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%q: %v", name, want, err)
			}
		})
	}
}

func TestBillingSettingsDefaultToUnset(t *testing.T) {
	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingAccount != "" || cfg.BillingExportTable != "" || cfg.BillingService != "C7E2-9256-1C43" || cfg.BillingJobProject != "" {
		t.Fatalf("defaults: %+v", cfg)
	}
}
