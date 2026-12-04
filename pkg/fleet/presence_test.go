package fleet

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestPresence(t *testing.T) {
	code, err := NewPresenceCode(bytes.NewReader(bytes.Repeat([]byte{0xab}, 16)))
	if err != nil || code != "fpc_"+strings.Repeat("ab", 16) || !ValidPresenceCode(code) {
		t.Fatalf("%q %v", code, err)
	}
	if _, err := NewPresenceCode(bytes.NewReader([]byte{1, 2})); err == nil {
		t.Fatal("short read must fail")
	}
	if ValidPresenceCode("fpc_zz") || ValidPresenceCode("x") {
		t.Fatal("ValidPresenceCode")
	}
	cur := "fpc_" + strings.Repeat("11", 16)
	prev := "fpc_" + strings.Repeat("22", 16)
	old := "fpc_" + strings.Repeat("33", 16)
	ev := Evidence{Presence: []PresenceHash{
		{HashPresenceCode(cur), t0.Add(time.Hour)},
		{HashPresenceCode(prev), t0.Add(time.Minute)},
		{HashPresenceCode(old), t0.Add(-time.Second)},
	}}
	for code, want := range map[string]bool{
		cur: true, prev: true, old: false,
		"fpc_" + strings.Repeat("44", 16): false, "": false, "garbage": false,
	} {
		if got := ev.PresenceValid(code, t0); got != want {
			t.Errorf("%s: got %v", code, got)
		}
	}
	if ev.PresenceValid(prev, t0.Add(2*time.Minute)) {
		t.Error("previous must expire")
	}
	if (Evidence{}).PresenceValid(cur, t0) {
		t.Error("no hashes")
	}
}
