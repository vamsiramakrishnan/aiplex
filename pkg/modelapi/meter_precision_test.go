package modelapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEmbeddingCountersRequireExactIntegers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		amounts []string
		want    int64
	}{
		{"whole", []string{"3.00", "1.2e1"}, 15},
		{"quoted", []string{`"9"`}, -1},
		{"fraction lost in float", []string{"2.000000000000000000001"}, -1},
		{"underflow", []string{"1e-99999"}, -1},
		{"boundary", []string{"9007199254740991", "1"}, 1 << 53},
		{"sum beyond precision bound", []string{"9007199254740991", "2"}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []string
			for _, v := range tc.amounts {
				entries = append(entries, `{"embeddings":{"statistics":{"token_count":`+v+`}}}`)
			}
			var got jsonObservation
			err := embeddingPredictUsage(&got, "surface", Operation{ID: "models.predict"}, []byte("["+strings.Join(entries, ",")+"]"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.want < 0 {
				if got.usage != nil || got.nativeTerminal {
					t.Errorf("indeterminate quantity observed: %+v", got.usage)
				}
			} else if got.usage == nil || got.usage.Counters["input_tokens"] != tc.want {
				t.Errorf("got %+v, want %d", got.usage, tc.want)
			}
		})
	}
}

func TestOversizedUsageBreakdownsNeverWrap(t *testing.T) {
	// At 2^53 per entry, 2048 entries wrap an unchecked int64 to zero.
	repeat := func(row string) string {
		return "[" + strings.TrimSuffix(strings.Repeat(row+",", 2048), ",") + "]"
	}
	body := `{"inputTokens":5,"cacheWriteInputTokens":0,"cacheDetails":` + repeat(`{"ttl":"5m","inputTokens":9007199254740992}`) + "}"
	if got, err := bedrockUsageCounters([]byte(body)); err == nil {
		t.Errorf("Bedrock cache sum wrapped: %v", got)
	}
	fields := map[string]json.RawMessage{"promptTokenCount": []byte("0"), "promptTokensDetails": []byte(repeat(`{"modality":"TEXT","tokenCount":9007199254740992}`))}
	counters := map[string]int64{}
	if err := modalityCounters(fields, counters); err == nil {
		t.Errorf("Gemini modality sum wrapped: %v", counters)
	}
}

func FuzzTranscriptionMilliseconds(f *testing.F) {
	f.Add(uint32(2007), false)
	f.Add(uint32(1000), true)
	f.Add(uint32(0), false)
	f.Add(uint32(0), true)
	f.Fuzz(func(t *testing.T, ms uint32, extra bool) {
		seconds := fmt.Sprintf("%d.%03d", ms/1000, ms%1000)
		want := int64(ms)
		if extra {
			seconds += "0000000000000000001"
			want++
		}
		usage := []byte(`{"type":"duration","seconds":` + seconds + "}")
		ws, duration := transcriptionUsage(usage)
		http, err := mediaTranscriptionUsage(usage)
		if err != nil || !duration || ws["transcription_audio_milliseconds"] != want || http[CounterAudioInputMilliseconds] != want {
			t.Fatalf("%s seconds: ws=%v http=%v err=%v want %d ms", seconds, ws, http, err, want)
		}
	})
}
