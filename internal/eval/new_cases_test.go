package eval

import (
	"os"
	"path/filepath"
	"testing"
)

// Seeds for budgeted cases must compile; the tests are expected to fail until
// the agent does the work.
func TestBudgetedCaseSeedsCompile(t *testing.T) {
	cases := map[string]EvalCase{}
	for _, c := range CodingSuite() {
		if c.MaxToolCalls > 0 {
			cases[c.ID] = c
		}
	}
	if len(cases) < 2 {
		t.Fatalf("expected at least 2 budgeted cases, got %d", len(cases))
	}
	for id, c := range cases {
		ws := t.TempDir()
		for name, body := range c.SeedFiles {
			target := filepath.Join(ws, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := runGoCmd(ws, "build", "./..."); err != nil {
			t.Fatalf("%s seed does not compile: %v", id, err)
		}
	}
}
