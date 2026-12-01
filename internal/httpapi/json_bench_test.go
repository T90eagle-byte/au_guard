package httpapi

import (
	"testing"
)

func BenchmarkDecodeEvent(b *testing.B) {
	raw := []byte("{\"id\":\"evt-bench\",\"kind\":\"auth\",\"severity\":3,\"message\":\"observation\",\"artifact\":\"sample.txt\"}")
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		event, err := decodeEvent(raw, maxBody)
		if err != nil || event.ID != "evt-bench" {
			b.Fatalf("decode: event=%+v err=%v", event, err)
		}
	}
}
