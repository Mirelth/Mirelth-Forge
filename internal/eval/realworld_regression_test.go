package eval

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

func TestRealworldRegressionSuite(t *testing.T) {
	cases := RealworldRegressionSuite()
	if len(cases) < 2 || len(cases) > 3 {
		t.Fatalf("expected 2-3 offline regressions, got %d", len(cases))
	}
	docs := readSelfBootstrapDoc(t)
	seen := map[string]bool{}
	for _, tc := range cases {
		if tc.ID == "" || !strings.HasPrefix(tc.ID, "regression-") {
			t.Fatalf("invalid regression ID %q", tc.ID)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate regression ID %q", tc.ID)
		}
		seen[tc.ID] = true
		if tc.Title == "" || tc.Run == nil {
			t.Fatalf("incomplete regression %+v", tc)
		}
		if !strings.Contains(docs, tc.ID) {
			t.Fatalf("%s is not documented in docs/self-bootstrap.md", tc.ID)
		}
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			for _, goos := range tc.SkipOn {
				if goruntime.GOOS == goos {
					t.Skipf("%s does not apply on %s", tc.ID, goos)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := tc.Run(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readSelfBootstrapDoc(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "docs", "self-bootstrap.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regressions must stay documented)", path, err)
	}
	return string(raw)
}
