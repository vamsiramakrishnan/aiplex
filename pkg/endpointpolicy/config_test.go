package endpointpolicy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestConfigDurations(t *testing.T) {
	const key = "network.response_header_timeout"
	decode := func(value string) (time.Duration, error) {
		var c Config
		err := json.Unmarshal([]byte(`{"allowed_origins":["https://example.com"],"response_header_timeout":`+value+`}`), &c)
		return c.ResponseHeaderTimeout, err
	}
	for value, want := range map[string]time.Duration{
		`"300s"`:       300 * time.Second,
		`"1h30m"`:      90 * time.Minute,
		`300000000000`: 300 * time.Second,
		`"100ms"`:      100 * time.Millisecond,
		`"24h"`:        24 * time.Hour,
		`0`:            0,
		`"0s"`:         0,
		`null`:         0,
	} {
		if got, err := decode(value); err != nil || got != want {
			t.Errorf("%s: got %s, %v, want %s", value, got, err, want)
		}
	}

	const (
		outOfRange    = `; it must be between 100ms and 24h (a bare number is nanoseconds; write "300s" for 300 seconds)`
		notADuration  = key + ` is not a duration; write "300s" for 300 seconds, or a whole number of nanoseconds`
		unknownMember = `unknown field "response_header_timeuot"`
	)
	for value, want := range map[string]string{
		`300`:                                key + " is 300ns" + outOfRange,
		`-1`:                                 key + " is -1ns" + outOfRange,
		`"99ms"`:                             key + " is 99ms" + outOfRange,
		`"25h"`:                              key + " is 25h0m0s" + outOfRange,
		`"300"`:                              notADuration,
		`3e11`:                               notADuration,
		`true`:                               notADuration,
		`""`:                                 notADuration,
		`{}`:                                 notADuration,
		`100000000000000000000`:              notADuration,
		`0,"response_header_timeuot":"300s"`: unknownMember,
	} {
		if _, err := decode(value); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %s", value, err, want)
		}
	}
}

func TestConfigDecodesEveryLimit(t *testing.T) {
	var got Config
	if err := json.Unmarshal([]byte(`{
		"allowed_origins": ["https://example.com"],
		"allow_private_cidrs": ["10.0.0.0/8"],
		"allow_loopback": true,
		"timeout": "1s",
		"connect_timeout": "2s",
		"response_header_timeout": "3s",
		"request_timeout": "4s"
	}`), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.AllowedOrigins) != 1 || len(got.AllowPrivateCIDRs) != 1 || !got.AllowLoopback {
		t.Errorf("destinations: %+v", got)
	}
	if got.Timeout != time.Second || got.ConnectTimeout != 2*time.Second || got.ResponseHeaderTimeout != 3*time.Second || got.RequestTimeout != 4*time.Second {
		t.Errorf("limits: %+v", got)
	}
}

// A quota attempt and a governance binding are pinned to a digest of this
// encoding. It has to stay what version 2.2.0 wrote for the same file.
func TestConfigEncodingUnchanged(t *testing.T) {
	for file, want := range map[string]string{
		`{"allowed_origins": ["https://models.example.com"], "allow_private_cidrs": ["10.0.0.0/8"], "allow_loopback": true, "timeout": 60000000000}`: `{"allowed_origins":["https://models.example.com"],"allow_private_cidrs":["10.0.0.0/8"],"allow_loopback":true,"timeout":60000000000}`,
		`{"allowed_origins": ["https://models.example.com"], "allow_private_cidrs": [], "timeout": 0}`:                                               `{"allowed_origins":["https://models.example.com"]}`,
		`{}`:   `{"allowed_origins":null}`,
		`null`: `{"allowed_origins":null}`,
	} {
		var c Config
		if err := json.Unmarshal([]byte(file), &c); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(c); err != nil || string(got) != want {
			t.Errorf("%s\n got %s, %v\nwant %s", file, got, err, want)
		}
	}
}
