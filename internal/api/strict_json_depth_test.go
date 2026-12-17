package api

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

func TestStrictJSONValidatorsRejectEightMiBNestedArrays(t *testing.T) {
	t.Parallel()

	const eightMiB = 8 << 20
	deepUnclosed := bytes.Repeat([]byte("["), eightMiB)
	deepBalanced := append(bytes.Repeat([]byte("["), eightMiB/2), bytes.Repeat([]byte("]"), eightMiB/2)...)

	wrappedPrefix := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`
	wrappedBalanced := make([]byte, 0, len(wrappedPrefix)+eightMiB+1)
	wrappedBalanced = append(wrappedBalanced, wrappedPrefix...)
	wrappedBalanced = append(wrappedBalanced, bytes.Repeat([]byte("["), (eightMiB-64)/2)...)
	wrappedBalanced = append(wrappedBalanced, bytes.Repeat([]byte("]"), (eightMiB-64)/2)...)
	wrappedBalanced = append(wrappedBalanced, '}')

	for _, namePayload := range []struct {
		name    string
		payload []byte
	}{
		{"unclosed_8mib", deepUnclosed},
		{"balanced_8mib", deepBalanced},
		{"wrapped_object_8mib", wrappedBalanced},
	} {
		t.Run("modelapi.ValidateJSON/"+namePayload.name, func(t *testing.T) {
			if err := modelapi.ValidateJSON(namePayload.payload); err == nil {
				t.Fatalf("modelapi.ValidateJSON accepted %s", namePayload.name)
			}
		})
		t.Run("harnessfragment.ParseObject/"+namePayload.name, func(t *testing.T) {
			if _, err := harnessfragment.ParseObject(namePayload.payload); err == nil {
				t.Fatalf("harnessfragment.ParseObject accepted %s", namePayload.name)
			}
		})
		t.Run("a2aprotocol.ParseRequest/"+namePayload.name, func(t *testing.T) {
			if _, err := a2aprotocol.ParseRequest(namePayload.payload); err == nil {
				t.Fatalf("a2aprotocol.ParseRequest accepted %s", namePayload.name)
			}
		})
		t.Run("a2aprotocol.ParseAgentCard/"+namePayload.name, func(t *testing.T) {
			if _, err := a2aprotocol.ParseAgentCard(namePayload.payload); err == nil {
				t.Fatalf("a2aprotocol.ParseAgentCard accepted %s", namePayload.name)
			}
		})
		t.Run("toolexec.ValidateResponse/"+namePayload.name, func(t *testing.T) {
			if err := toolexec.ValidateResponse(namePayload.payload, json.RawMessage("1")); err == nil {
				t.Fatalf("toolexec.ValidateResponse accepted %s", namePayload.name)
			}
		})
	}

	// Ensure egresscallout.DecodeEvaluateRequest and ExtractTarget reject 8 MiB nested JSON.
	t.Run("egresscallout.DecodeEvaluateRequest/wrapped_object_8mib", func(t *testing.T) {
		var raw json.RawMessage = deepBalanced
		if len(raw) == 0 || !strings.HasPrefix(string(raw), "[") {
			t.Fatal("invalid fixture")
		}
		if _, err := egresscallout.DecodeEvaluateRequest(wrappedBalanced); err == nil {
			t.Fatal("egresscallout.DecodeEvaluateRequest accepted 8 MiB nested body")
		}
		if _, err := egresscallout.ExtractTarget(egresscallout.EvaluateRequest{
			ProxyID:         "swp-1",
			AccessPointID:   "ide",
			WireFormat:      egresscallout.WireOpenAI,
			DestinationHost: "api.openai.com",
			DestinationPath: "/v1/chat/completions",
			Method:          "POST",
			Body:            wrappedBalanced,
		}); err == nil {
			t.Fatal("egresscallout.ExtractTarget accepted 8 MiB nested body")
		}
	})
}
