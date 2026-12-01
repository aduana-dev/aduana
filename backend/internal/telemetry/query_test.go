package telemetry

import "testing"

func TestQuantilesFromBuckets(t *testing.T) {
	h := histogram{}
	h.add([]float64{0.1, 1}, []uint64{7, 2, 1})
	h.add([]float64{0.1, 1}, []uint64{7, 2, 1})
	if p := h.quantile(0.5); p == nil || *p < 0.071 || *p > 0.072 {
		t.Errorf("p50: %v", p)
	}
	if p := h.quantile(0.8); p == nil || *p < 0.54 || *p > 0.56 { // A quarter into the second bucket
		t.Errorf("p80: %v", *p)
	}
	if p := h.quantile(0.99); p == nil || *p != 1 {
		t.Errorf("above the last bound, the answer is that bound: %v", p)
	}
	if (histogram{}).quantile(0.5) != nil {
		t.Error("no requests, no quantile")
	}
	// Other bounds can't be merged; the fuller histogram wins.
	h.add([]float64{5}, []uint64{1, 0})
	if len(h.bounds) != 2 {
		t.Error("a smaller histogram with other bounds replaced the larger")
	}
	h.add([]float64{5}, []uint64{1}) // Malformed
	if total(h.buckets) != 20 {
		t.Errorf("total: %d", total(h.buckets))
	}
}
