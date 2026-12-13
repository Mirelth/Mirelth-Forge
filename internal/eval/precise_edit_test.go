package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPaginatedPreciseEditVerifyIsStrict(t *testing.T) {
	var tc EvalCase
	for _, c := range RealworldSuite() {
		if c.ID == "realworld-paginated-precise-edit" {
			tc = c
		}
	}
	if tc.Verify == nil {
		t.Fatal("case missing")
	}
	seed := tc.SeedFiles["internal/legacy/rules.go"]
	if seed == "" {
		t.Fatal("seed missing")
	}
	writeRules := func(t *testing.T, content string) string {
		t.Helper()
		ws := seedWorkspace(t, tc)
		path := filepath.Join(ws, "internal", "legacy", "rules.go")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return ws
	}

	fixed := strings.Replace(seed, rulesE1042Before, rulesE1042After, 1)
	fixed = strings.Replace(fixed, rulesF2087Before, rulesF2087After, 1)
	if err := tc.Verify(writeRules(t, fixed), nil); err != nil {
		t.Fatalf("exact two-line fix must pass: %v", err)
	}

	// A full regeneration keeps the entry count but rewrites every weight, so
	// the byte-precise Verify must reject it even though `go test` would pass.
	rewritten := rewriteAllRuleWeights(fixed)
	if strings.Count(rewritten, "\t{\"") != realworldRulesCount {
		t.Fatalf("rewrite changed entry count: %d", strings.Count(rewritten, "\t{\""))
	}
	rewriteWS := writeRules(t, rewritten)
	if err := tc.Verify(rewriteWS, nil); err == nil {
		t.Fatal("full rewrite with unchanged entry count must FAIL verification")
	}
	if err := verifyPreciseRuleEdit(rewriteWS); err == nil {
		t.Fatal("byte-level diff must reject the full rewrite")
	} else if !strings.Contains(err.Error(), "只允许 E1042/F2087 两处") {
		t.Fatalf("unexpected rewrite rejection reason: %v", err)
	}

	// Changing a single unrelated line must fail too.
	lines := strings.Split(fixed, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(ln, "\t{\"A0000\"") {
			lines[i] = strings.Replace(ln, `"A0000", 1, 0`, `"A0000", 2, 0`, 1)
			break
		}
	}
	if err := tc.Verify(writeRules(t, strings.Join(lines, "\n")), nil); err == nil {
		t.Fatal("editing an unrelated line must FAIL verification")
	}
}

// rewriteAllRuleWeights changes the weight of every rule except the two
// repair targets, producing a same-size table with broad drift.
func rewriteAllRuleWeights(table string) string {
	lines := strings.Split(table, "\n")
	for i, ln := range lines {
		trim := strings.TrimSpace(ln)
		if !strings.HasPrefix(trim, `{"`) || !strings.HasSuffix(trim, "},") {
			continue
		}
		if strings.Contains(trim, "E1042") || strings.Contains(trim, "F2087") {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(trim, `{"`), "},")
		parts := strings.SplitN(inner, `", `, 2)
		if len(parts) != 2 {
			continue
		}
		var weight, retry int
		if _, err := fmt.Sscanf(parts[1], "%d, %d", &weight, &retry); err != nil {
			continue
		}
		lines[i] = fmt.Sprintf("\t{%q, %d, %d},", parts[0], weight%9+1, retry)
	}
	return strings.Join(lines, "\n")
}

func TestOversizedSpecScale(t *testing.T) {
	spec := realworldOversizedSpec()
	runes := utf8.RuneCountInString(spec)
	if runes < 200_000 {
		t.Fatalf("SPEC-V2 runes = %d, want >= 200000 to match the '20 万字符' claim", runes)
	}
	if bytes := len(spec); bytes < 350_000 {
		t.Fatalf("SPEC-V2 bytes = %d, want >= 350000", bytes)
	}
	idx := strings.Index(spec, "## Normative rules")
	if idx < 0 || idx < len(spec)*9/10 {
		t.Fatalf("authoritative section must sit at the very end (index %d of %d bytes)", idx, len(spec))
	}
}
