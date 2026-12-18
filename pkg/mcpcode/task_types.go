package mcpcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// TaskSpec pins a reusable program and its verifier to reviewed interfaces.
type TaskSpec struct {
	Source      string `json:"source"`
	Verify      string `json:"verify"`
	Input       any    `json:"input,omitempty"`
	MaxCalls    int    `json:"max_calls"`
	VerifyCalls int    `json:"verify_calls"`
	MaxUSD      string `json:"max_usd,omitempty"`
	VerifyUSD   string `json:"verify_usd,omitempty"`
	Contract    string `json:"contract,omitempty"`
}

type TaskRequest struct {
	Key  string    `json:"key,omitempty"`
	Task *TaskSpec `json:"task,omitempty"`
}

type TaskAttempt struct {
	Phase     string `json:"phase"`
	RequestID string `json:"request_id"`
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
	Payer     string `json:"payer,omitempty"`
	Overrun   bool   `json:"overrun,omitempty"`
}

type TaskBalance struct {
	Unit          string `json:"unit"`
	Scale         uint8  `json:"scale"`
	Currency      string `json:"currency,omitempty"`
	Limit         int64  `json:"limit"`
	VerifyReserve int64  `json:"verify_reserve"`
	Held          int64  `json:"held"`
	Settled       int64  `json:"settled"`
	Available     int64  `json:"available"`
}

// TaskReceipt omits the input, source, tool arguments and replies.
type TaskReceipt struct {
	ID        string        `json:"id,omitempty"`
	State     string        `json:"state"`
	Contract  string        `json:"contract"`
	Reason    string        `json:"reason,omitempty"`
	ExpiresAt time.Time     `json:"expires_at,omitzero"`
	Attempts  []TaskAttempt `json:"attempts"`
	Budgets   []TaskBalance `json:"budgets"`
}

var (
	taskKey    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	taskPin    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	taskAmount = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})(\.[0-9]{1,18})?$`)
)

func ValidTaskKey(key string) bool { return taskKey.MatchString(key) }
func (s TaskSpec) Validate() error {
	for _, expr := range []string{s.Source, s.Verify} {
		if len(expr) > 8192 || !utf8.ValidString(expr) || strings.TrimSpace(expr) == "" {
			return errors.New("source and verify must each contain 1–8192 bytes of CEL")
		}
	}
	if s.MaxCalls < 2 || s.MaxCalls > MaxCalls || s.VerifyCalls < 1 || s.VerifyCalls >= s.MaxCalls {
		return errors.New("max_calls must be 2–32 and verify_calls must leave at least one work call")
	}
	if s.Contract != "" && !taskPin.MatchString(s.Contract) {
		return errors.New("contract must be a lowercase SHA-256 digest")
	}
	if s.MaxUSD != "" || s.VerifyUSD != "" {
		if !taskAmount.MatchString(s.MaxUSD) || !taskAmount.MatchString(s.VerifyUSD) {
			return errors.New("provide both max_usd and verify_usd as exact decimal strings")
		}
		total, ok := new(big.Rat).SetString(s.MaxUSD)
		reserve, valid := new(big.Rat).SetString(s.VerifyUSD)
		if !ok || !valid || reserve.Sign() <= 0 || reserve.Cmp(total) >= 0 {
			return errors.New("verify_usd must be positive and less than max_usd")
		}
	}
	return nil
}

// ParseTaskSpec rejects duplicate, misspelled and null control fields before
// decoding. The host converts USD strings at the configured meter's scale.
func ParseTaskSpec(raw []byte) (TaskSpec, error) {
	var fields map[string]json.RawMessage
	invalid := errors.New("expected a single task object up to 512 KiB with exact field names")
	if len(raw) > 512<<10 || toolexec.ValidateStrictJSON(raw) != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return TaskSpec{}, invalid
	}
	for key, value := range fields {
		switch key {
		case "input":
			continue
		case "source", "verify", "contract", "max_calls", "verify_calls", "max_usd", "verify_usd":
			if string(value) == "null" || string(value) == `""` {
				return TaskSpec{}, invalid
			}
		default:
			return TaskSpec{}, invalid
		}
	}
	var s TaskSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&s) != nil {
		return TaskSpec{}, invalid
	}
	return s, s.Validate()
}
