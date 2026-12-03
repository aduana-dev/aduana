package render

import "testing"

func TestResourceQuantities(t *testing.T) {
	for _, cpu := range CPUSteps {
		if (Resources{CPU: cpu}).Millicores() <= 0 {
			t.Errorf("CPU %s", cpu)
		}
	}
	for _, mem := range MemorySteps {
		if (Resources{Memory: mem}).MemoryBytes() <= 0 {
			t.Errorf("memory %s", mem)
		}
	}
	if r := (Resources{CPU: "1500m", Memory: "1536Mi"}); r.Millicores() != 1500 || r.MemoryBytes() != 1536<<20 {
		t.Errorf("got %d %d", r.Millicores(), r.MemoryBytes())
	}
	if r := (Resources{CPU: "2", Memory: "2Gi"}); r.Millicores() != 2000 || r.MemoryBytes() != 2<<30 {
		t.Errorf("got %d %d", r.Millicores(), r.MemoryBytes())
	}
}
