package endpointpolicy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

const (
	minFileTimeout = 100 * time.Millisecond // anything smaller is a unit mistake
	maxFileTimeout = 24 * time.Hour         // the largest max_stream_seconds
)

// FileDuration reads one duration of the connections file: a text such as
// "300s", or a whole number of nanoseconds, which is what files written before
// the text form hold. An absent or null value is 0. The error names key.
func FileDuration(key string, raw json.RawMessage) (time.Duration, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil
	}
	if ns, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return time.Duration(ns), nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if d, err := time.ParseDuration(text); err == nil {
			return d, nil
		}
	}
	return 0, fmt.Errorf(`%s is not a duration; write "300s" for 300 seconds, or a whole number of nanoseconds`, key)
}

// UnmarshalJSON reads the network object of the connections file. The decoder
// of the whole file cannot see into it, so it refuses unknown keys itself. The
// range is checked here and not in New, because only a file can hold a number
// in the wrong unit.
//
// There is no MarshalJSON on purpose: durations are encoded as nanoseconds, so
// the digests of an unchanged file stay the same.
func (c *Config) UnmarshalJSON(data []byte) error {
	type plain Config
	type network struct { // the name appears in decoding errors
		*plain
		Timeout               json.RawMessage `json:"timeout"`
		ConnectTimeout        json.RawMessage `json:"connect_timeout"`
		ResponseHeaderTimeout json.RawMessage `json:"response_header_timeout"`
		RequestTimeout        json.RawMessage `json:"request_timeout"`
	}
	file := network{plain: (*plain)(c)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return err
	}
	for _, limit := range []struct {
		key   string
		raw   json.RawMessage
		value *time.Duration
	}{
		{"network.timeout", file.Timeout, &c.Timeout},
		{"network.connect_timeout", file.ConnectTimeout, &c.ConnectTimeout},
		{"network.response_header_timeout", file.ResponseHeaderTimeout, &c.ResponseHeaderTimeout},
		{"network.request_timeout", file.RequestTimeout, &c.RequestTimeout},
	} {
		d, err := FileDuration(limit.key, limit.raw)
		if err != nil {
			return err
		}
		if d != 0 && (d < minFileTimeout || d > maxFileTimeout) {
			return fmt.Errorf(`%s is %s; it must be between 100ms and 24h (a bare number is nanoseconds; write "300s" for 300 seconds)`, limit.key, d)
		}
		*limit.value = d
	}
	return nil
}
