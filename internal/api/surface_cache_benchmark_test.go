package api

import (
	"context"
	"testing"
)

// BenchmarkAccessPointSurface measures reading one saved model surface for an
// access point: the store read, the decode and the validation.
func BenchmarkAccessPointSurface(b *testing.B) {
	f := newRouteFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := f.h.accessPointSurface(context.Background(), "tenant", "a"); err != nil {
			b.Fatal(err)
		}
	}
}
