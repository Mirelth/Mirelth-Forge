package config

import (
	"math"
	"testing"
)

func TestEstimateCostUSDDetailedCacheAndUnknown(t *testing.T) {
	// claude-sonnet-4-5: prompt $3/1M, output $15/1M, cache read $0.30/1M,
	// cache creation $3.75/1M.
	cost, known := EstimateCostUSDDetailed("claude-sonnet-4-5", 1_000_000, 10_000, 800_000, 100_000)
	if !known {
		t.Fatal("known model reported unknown pricing")
	}
	want := 0.1*3.00 + 0.8*0.30 + 0.1*3.75 + 0.01*15.00
	if math.Abs(cost-want) > 1e-9 {
		t.Fatalf("cost = %v, want %v", cost, want)
	}
	if _, ok := EstimateCostUSDDetailed("no-such-model-xyz", 100, 10, 0, 0); ok {
		t.Fatal("unknown model should report unknown pricing")
	}
}

func TestSynthPricingMapCoversCatalogAndVersion(t *testing.T) {
	m := SynthPricingMap()
	if _, ok := m["gpt-4o"]; !ok {
		t.Fatal("curated model missing from SynthPricingMap")
	}
	spec, ok := LookupModel("chatgpt-4o-latest")
	if !ok {
		t.Fatal("catalog model not found")
	}
	if _, ok := m[spec.ID]; !ok {
		t.Fatalf("catalog model %q missing from SynthPricingMap", spec.ID)
	}
	if spec.CacheCreationPer1M <= 0 && spec.PromptPricePer1M > 0 {
		t.Fatalf("catalog cache creation price not populated: %+v", spec)
	}
	v1 := PricingTableVersion()
	if v1 == "" || v1 != PricingTableVersion() {
		t.Fatalf("pricing version unstable: %q", v1)
	}
	if cur, ok := LookupModel("claude-sonnet-4-5"); !ok || cur.CacheCreationPer1M != 3.75 {
		t.Fatalf("curated cache creation price = %+v", cur)
	}
}
