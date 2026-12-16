// Package processproof binds one admitted HTTP exchange to a verified executable.
// The trusted forwarding component supplies the route and measures the program.
package processproof

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// Route matches the BAIC process assertion wire contract.
type Route struct {
	Channel     string `json:"channel"`
	Method      string `json:"method"`
	Target      string `json:"target"`
	AccessPoint string `json:"access_point,omitempty"`
	Proxy       string `json:"proxy,omitempty"`
	QuerySHA256 string `json:"query_sha256,omitempty"`
	BodySHA256  string `json:"body_sha256"`
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ManagedRoute(method, target string, body []byte) Route {
	return Route{Channel: "managed", Method: method, Target: target, BodySHA256: Digest(body)}
}

// EgressRoute preserves the exact representation of strings, numbers and object
// order across the evaluate envelope. Only insignificant JSON whitespace is lost.
func EgressRoute(method, host, path, queryDigest, accessPoint, proxy string, body []byte) (Route, error) {
	if strings.Contains(path, "?") || (queryDigest != "" && !ValidDigest(queryDigest)) {
		return Route{}, errors.New("invalid egress target or query digest")
	}
	var compact bytes.Buffer
	if len(body) > 0 {
		if err := json.Compact(&compact, body); err != nil {
			return Route{}, errors.New("invalid egress JSON")
		}
	}
	return Route{Channel: "egress", Method: method, Target: "https://" + host + path, AccessPoint: accessPoint, Proxy: proxy, QuerySHA256: queryDigest, BodySHA256: Digest(compact.Bytes())}, nil
}

func ValidDigest(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == sha256.Size*2 && value == strings.ToLower(value) && err == nil
}

// DecodeStrict rejects multiple values, unknown fields and duplicate object keys.
func DecodeStrict(data []byte, target any) error {
	if !utf8.Valid(data) || modelapi.ValidateJSON(data) != nil {
		return errors.New("invalid or ambiguous JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return errors.New("unexpected field or invalid value in JSON")
	}
	return nil
}
