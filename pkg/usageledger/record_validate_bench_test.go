package usageledger

import "testing"

// typicalManagedModelRecord is a successful managed model call with token
// counts, a cache read, a settled cost and the usual identity fields.
func typicalManagedModelRecord() Record {
	r := record("tenant-1", "ul_bench", base)
	r.RequestID = "req-0123456789abcdef"
	r.TraceID = "0af7651916cd43dd8448eb211c80319c"
	r.SpanID = "b7ad6b7169203331"
	r.AccessPointID = "ap-team-a"
	r.ClientID = "client-1"
	r.Operation = "generate"
	r.ModelVersion = "2026-01"
	r.Usage = &Usage{InputTokens: Int64(1200), OutputTokens: Int64(340), CacheReadTokens: Int64(800)}
	r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "4212", Scale: 6, PriceID: "price-gemini-flash-2026"}
	return r
}

// BenchmarkRecordValidate measures Record.ValidateWith on a typical managed
// model record. It is the check every recorded call runs on the recorder's writer.
func BenchmarkRecordValidate(b *testing.B) {
	r := typicalManagedModelRecord()
	opts := ValidationOptions{MaxTokens: 5_000_000_000}
	if err := r.ValidateWith(opts); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := r.ValidateWith(opts); err != nil {
			b.Fatal(err)
		}
	}
}
