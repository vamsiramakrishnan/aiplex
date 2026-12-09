package modelapi

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateJSONDepthLimitsAndDeepArraysDoNotOverflow(t *testing.T) {
	t.Parallel()

	// Exact boundary: 128 nested arrays containing a scalar passes.
	okArray := []byte(strings.Repeat("[", MaxJSONDepth) + "1" + strings.Repeat("]", MaxJSONDepth))
	if err := ValidateJSON(okArray); err != nil {
		t.Fatalf("expected depth %d array to pass, got %v", MaxJSONDepth, err)
	}

	// 128 nested empty arrays also pass.
	okEmpty := []byte(strings.Repeat("[", MaxJSONDepth) + strings.Repeat("]", MaxJSONDepth))
	if err := ValidateJSON(okEmpty); err != nil {
		t.Fatalf("expected depth %d empty array to pass, got %v", MaxJSONDepth, err)
	}

	// 129 nested arrays (populated and empty) fail cleanly.
	tooDeep := []byte(strings.Repeat("[", MaxJSONDepth+1) + "1" + strings.Repeat("]", MaxJSONDepth+1))
	if err := ValidateJSON(tooDeep); err == nil {
		t.Fatalf("expected depth %d array to be rejected", MaxJSONDepth+1)
	}
	tooDeepEmpty := []byte(strings.Repeat("[", MaxJSONDepth+1) + strings.Repeat("]", MaxJSONDepth+1))
	if err := ValidateJSON(tooDeepEmpty); err == nil {
		t.Fatalf("expected depth %d empty array to be rejected", MaxJSONDepth+1)
	}

	// 129 nested objects fail cleanly; 128 nested objects pass.
	okObj := []byte(strings.Repeat(`{"a":`, MaxJSONDepth-1) + `{}` + strings.Repeat(`}`, MaxJSONDepth-1))
	if err := ValidateJSON(okObj); err != nil {
		t.Fatalf("expected depth %d object to pass, got %v", MaxJSONDepth, err)
	}
	badObj := []byte(strings.Repeat(`{"a":`, MaxJSONDepth) + `{}` + strings.Repeat(`}`, MaxJSONDepth))
	if err := ValidateJSON(badObj); err == nil {
		t.Fatalf("expected depth %d object to be rejected", MaxJSONDepth+1)
	}

	// Regression for remote stack-overflow DoS: 8 MiB of '[' (and balanced 4 MiB '[' + 4 MiB ']').
	const eightMiB = 8 << 20
	unclosed8MiB := bytes.Repeat([]byte("["), eightMiB)
	if err := ValidateJSON(unclosed8MiB); err == nil {
		t.Fatal("expected 8 MiB nested '[' payload to fail cleanly")
	}
	balanced8MiB := append(bytes.Repeat([]byte("["), eightMiB/2), bytes.Repeat([]byte("]"), eightMiB/2)...)
	if err := ValidateJSON(balanced8MiB); err == nil {
		t.Fatal("expected 8 MiB balanced nested array payload to fail cleanly")
	}
}

func TestHasCaseVariantKey(t *testing.T) {
	t.Parallel()

	if k, bad := HasCaseVariantKey(map[string]string{"model": "gpt-4o", "stream": "false"}, "model", "stream"); bad || k != "" {
		t.Fatalf("canonical keys flagged as case variants: (%q, %v)", k, bad)
	}
	if k, bad := HasCaseVariantKey(map[string]string{"MoDeL": "gpt-4o"}, "model", "stream"); !bad || k != "MoDeL" {
		t.Fatalf("expected MoDeL variant detection, got (%q, %v)", k, bad)
	}
	if err := rejectCaseVariants(map[string]any{"CachedContent": "c1"}, "model", "cachedContent"); err == nil {
		t.Fatal("expected rejectCaseVariants to fail on CachedContent vs cachedContent")
	}
	if err := rejectCaseVariants(map[string]any{"cachedContent": "c1"}, "model", "cachedContent"); err != nil {
		t.Fatalf("unexpected error for canonical cachedContent: %v", err)
	}
}
