package resources

import (
	"strings"
	"testing"
	"time"
)

func TestNonceKey(t *testing.T) {
	until := time.Now().UTC().Add(time.Minute).Truncate(time.Second).Add(time.Nanosecond)
	key, expiry, err := NonceKey("a", "bc", "d", until)
	if err != nil || len(key) != 64 || expiry.Before(until) || expiry.Sub(until) >= time.Microsecond {
		t.Fatal(key, expiry, err)
	}
	if other, _, err := NonceKey("ab", "c", "d", until); err != nil || key == other {
		t.Fatal("ambiguous compound key", err)
	}
	for _, ids := range [][3]string{{"", "b", "c"}, {"a", "", "c"}, {"a", "b", ""}, {"a", "b\x00", "c"}, {"a", "b", strings.Repeat("c", 513)}} {
		if _, _, err := NonceKey(ids[0], ids[1], ids[2], until); err == nil {
			t.Fatalf("unexpectedly accepted %q", ids)
		}
	}
	if _, _, err := NonceKey("a", "bc", "d", time.Now().Add(-time.Minute)); err == nil {
		t.Fatal("accepted an expired claim")
	}
}
