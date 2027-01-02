package ptc

import (
	"context"
	"encoding/json"
	"testing"
)

func TestParallelNegativeLengthReturnsErrorWithoutPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Run panicked on negative length: %v", r)
		}
	}()
	_, err := Run(context.Background(), `tools.parallel({length: -1});`, EmptyExecutor{}, Limits{})
	if err == nil {
		t.Fatal("expected an error for negative tools.parallel length")
	}
}

func TestParallelHugeLengthRejectedBeforeAllocation(t *testing.T) {
	_, err := Run(context.Background(), `tools.parallel({length: 1e9});`, EmptyExecutor{}, Limits{})
	if err == nil {
		t.Fatal("expected an error for oversized tools.parallel length")
	}
}

func TestHeapAllocMetricsRead(t *testing.T) {
	if got := heapAlloc(); got == 0 {
		t.Fatal("heapAlloc returned 0")
	}
}

func TestPatchedGojaStringSemantics(t *testing.T) {
	res, err := Run(context.Background(), `
JSON.stringify({
  upper: "stra\u00dfe".toUpperCase(),
  dotted: "\u0130".toLowerCase(),
  sigma: "\u039f\u03a3".toLowerCase(),
  nfc: "e\u0301".normalize("NFC"),
  cmp: "a".localeCompare("b")
});`, EmptyExecutor{}, Limits{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got struct {
		Upper  string `json:"upper"`
		Dotted string `json:"dotted"`
		Sigma  string `json:"sigma"`
		NFC    string `json:"nfc"`
		Cmp    int    `json:"cmp"`
	}
	if err := json.Unmarshal([]byte(res.Output), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", res.Output, err)
	}
	if got.Upper != "STRASSE" {
		t.Fatalf("toUpperCase(straße) = %q, want STRASSE", got.Upper)
	}
	if got.Dotted != "i\u0307" {
		t.Fatalf("toLowerCase(İ) = %q, want i+combining dot", got.Dotted)
	}
	if got.Sigma != "\u03bf\u03c2" {
		t.Fatalf("toLowerCase(ΟΣ) = %q, want ος", got.Sigma)
	}
	if got.NFC != "\u00e9" {
		t.Fatalf("normalize NFC = %q, want é", got.NFC)
	}
	if got.Cmp >= 0 {
		t.Fatalf("localeCompare(a,b) = %d, want <0", got.Cmp)
	}
}
