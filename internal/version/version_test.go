package version

import "testing"

func TestSetAndGet(t *testing.T) {
	old := Get()
	defer Set(old)

	Set("9.9.9")
	if got := Get(); got != "9.9.9" {
		t.Fatalf("Get() = %q, want 9.9.9", got)
	}

	Set("  ")
	if got := Get(); got != "9.9.9" {
		t.Fatalf("empty Set changed version to %q", got)
	}
}
