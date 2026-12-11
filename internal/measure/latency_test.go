package measure

import "testing"

func f(v float64) *float64 { return &v }

func TestPartsSplit(t *testing.T) {
	parts, ok := Parts(Latency{DelayS: f(100), SiteLagS: f(70), PollGapS: f(30),
		QueueS: f(40), BudgetWaitS: f(12), FetchS: f(0.8), ProcessS: f(0.02)})
	if !ok {
		t.Fatal("not split")
	}
	want := []float64{70, 30, 0, 40, 12, 0.8, 0.02}
	for i := range want {
		if parts[i] != want[i] {
			t.Fatalf("parts = %v, want %v", parts, want)
		}
	}
	if name, advice := Bottleneck(parts); name != PartSiteLag || advice == "" {
		t.Fatalf("bottleneck = %q %q", name, advice)
	}
}

func TestPartsUnsplitDiscovery(t *testing.T) {
	parts, ok := Parts(Latency{DelayS: f(3000), QueueS: f(5), BudgetWaitS: f(1), FetchS: f(1), ProcessS: f(0)})
	if !ok || parts[2] != 3000 || parts[0] != 0 || parts[1] != 0 {
		t.Fatalf("parts = %v ok=%v", parts, ok)
	}
	if name, _ := Bottleneck(parts); name != PartDiscovery {
		t.Fatalf("bottleneck = %q", name)
	}
}

func TestPartsMissing(t *testing.T) {
	if _, ok := Parts(Latency{DelayS: f(10)}); ok {
		t.Fatal("a record without stage fields must not split")
	}
	for _, n := range PartNames {
		if Advice[n] == "" || Meaning[n] == "" {
			t.Errorf("no advice or meaning for %q", n)
		}
	}
}
