package otlpingest

import (
	"bytes"
	"compress/gzip"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

func FuzzOTLPIngestLogs(f *testing.F) {
	jsonValid := []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1794312000000000000","body":{"stringValue":"claude_code.api_request"},"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}},{"key":"model","value":{"stringValue":"claude-sonnet-4-5"}},{"key":"input_tokens","value":{"intValue":"100"}},{"key":"output_tokens","value":{"intValue":"20"}}]}]}]}]}`)
	jsonNoTokens := []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1794312000000000000","body":{"stringValue":"claude_code.api_request"},"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}},{"key":"model","value":{"stringValue":"claude-sonnet-4-5"}}]}]}]}]}`)
	jsonNegative := []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1794312000000000000","body":{"stringValue":"claude_code.api_request"},"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}},{"key":"model","value":{"stringValue":"claude-sonnet-4-5"}},{"key":"input_tokens","value":{"intValue":"-5"}}]}]}]}]}`)

	pbMsg := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex_cli_rs"}}}},
			},
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: 1794312000000000000,
					Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.response.completed"}},
					Attributes: []*commonpb.KeyValue{
						{Key: "event.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "codex.response.completed"}}},
						{Key: "model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gpt-5"}}},
					},
				}},
			}},
		}},
	}
	pbBytes, _ := proto.Marshal(pbMsg)

	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(jsonValid)
	_ = gzw.Close()

	f.Add(uint8(0), jsonValid)
	f.Add(uint8(0), jsonNoTokens)
	f.Add(uint8(0), jsonNegative)
	f.Add(uint8(1), pbBytes)
	f.Add(uint8(2), gzBuf.Bytes())

	now := time.Unix(0, 1794312000000000000).UTC().Add(time.Minute)
	sender := Sender{TenantID: "t1", PrincipalID: "p1", CallerKind: "user"}
	const maxWire = 64 << 10
	const maxDecoded = 128 << 10

	f.Fuzz(func(t *testing.T, mode uint8, raw []byte) {
		if len(raw) > maxWire {
			return
		}
		encoding := ""
		kind := KindJSON
		switch mode % 3 {
		case 1:
			kind = KindProtobuf
		case 2:
			encoding = "gzip"
		}
		decoded, err := ReadBody(bytes.NewReader(raw), encoding, maxWire, maxDecoded)
		if err != nil {
			return
		}
		if int64(len(decoded)) > maxDecoded {
			t.Fatalf("ReadBody exceeded maxDecoded (%d > %d)", len(decoded), maxDecoded)
		}
		var req collogs.ExportLogsServiceRequest
		if err := Unmarshal(kind, decoded, &req); err != nil {
			return
		}
		res := MapLogs(&req, sender, now, 0)
		for _, rec := range res.Records {
			if rec.Usage == nil {
				continue
			}
			for _, field := range []struct {
				name string
				val  *int64
			}{
				{"input_tokens", rec.Usage.InputTokens},
				{"output_tokens", rec.Usage.OutputTokens},
				{"cache_read_tokens", rec.Usage.CacheReadTokens},
				{"cache_write_tokens", rec.Usage.CacheWriteTokens},
				{"reasoning_tokens", rec.Usage.ReasoningTokens},
				{"total_tokens", rec.Usage.TotalTokens},
			} {
				if field.val != nil && *field.val < 0 {
					t.Fatalf("negative %s mapped: %d", field.name, *field.val)
				}
			}
		}
	})
}

func TestOTLPMissingTokensRemainNil(t *testing.T) {
	noTokens := []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1794312000000000000","body":{"stringValue":"claude_code.api_request"},"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}},{"key":"model","value":{"stringValue":"claude-sonnet-4-5"}}]}]}]}]}`)
	var req collogs.ExportLogsServiceRequest
	if err := Unmarshal(KindJSON, noTokens, &req); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	res := MapLogs(&req, testSender, testNow, 0)
	if len(res.Records) != 1 {
		t.Fatalf("expected 1 record, got %d (errors=%v)", len(res.Records), res.Errors)
	}
	r := res.Records[0]
	if r.Usage != nil && (r.Usage.InputTokens != nil || r.Usage.OutputTokens != nil) {
		t.Fatalf("expected nil input/output tokens when omitted, got %+v", r.Usage)
	}
}
