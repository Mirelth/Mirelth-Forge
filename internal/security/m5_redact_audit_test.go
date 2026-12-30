package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestM51ExpandedSecretPatterns(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c", "[REDACTED:JWT]"},
		{"db uri", "postgres://admin:s3cretPass@db.example.com:5432/app", "[REDACTED:DB_PASSWORD]"},
		{"stripe", "sk_live_" + "51234567890abcdefghijklmn", "[REDACTED:STRIPE_KEY]"},
		{"stripe hook", "whsec_abcdefghijklmnopqrstuvwxyz123456", "[REDACTED:STRIPE_WEBHOOK]"},
		{"twilio", "SK" + "0123456789abcdef" + "0123456789abcdef", "[REDACTED:TWILIO_KEY]"},
		{"sendgrid", "SG.abcdefghijklmnopqrstuv.abcdefghijklmnopqrstuvwxyz0123456789", "[REDACTED:SENDGRID_KEY]"},
		{"datadog", "DD_API_KEY_0123456789abcdefghijklmnop", "[REDACTED:DATADOG_KEY]"},
		{"npm", "npm_abcdefghijklmnopqrstuvwxyz0123456789", "[REDACTED:NPM_TOKEN]"},
		{"pypi", "pypi-AgEIcHlwaS5vcmcabcdefghijklmnopqrstuvwxyz", "[REDACTED:PYPI_TOKEN]"},
		{"gcp sa", `{"type":"service_account","private_key_id":"0123456789abcdef0123456789abcdef01234567","client_email":"bot@proj.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIE...\n-----END PRIVATE KEY-----\n"}`, "[REDACTED:GCP_SA_KEY_ID]"},
	}
	for _, tc := range cases {
		out, hits := RedactSecrets(tc.in)
		if hits == 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: out=%q hits=%d want %q", tc.name, out, hits, tc.want)
		}
		if strings.Contains(out, "s3cretPass") || strings.Contains(out, "0123456789abcdefghijklmnop") && tc.name == "datadog" {
			t.Errorf("%s leaked raw secret: %q", tc.name, out)
		}
	}
}

func TestM51HighEntropyDetectionAndNoise(t *testing.T) {
	secret := "Zx9Qw2Er7Ty4Ui5Op6As3Df8Gh1Jk0LmN2bVc4Xz"
	out, hits := RedactSecrets("key=" + secret + " end")
	if hits != 1 || !strings.Contains(out, "[REDACTED:HIGH_ENTROPY]") || strings.Contains(out, secret) {
		t.Fatalf("high entropy token not redacted: out=%q hits=%d", out, hits)
	}
	for _, benign := range []string{
		"commit 0123456789abcdef0123456789abcdef01234567",
		"sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"https://github.com/Mirelth/Mirelth-Forge/internal/tools",
		"a normal sentence with several words and numbers 1234567890",
		"MIDDLE_0600_padding-line-0123456789abcdefghijklmnopqrstuvwxyz",
		"550e8400-e29b-41d4-a716-446655440000",
	} {
		if o, h := RedactSecrets(benign); h != 0 || o != benign {
			t.Errorf("benign text redacted unexpectedly: in=%q out=%q hits=%d", benign, o, h)
		}
	}
}

func TestM52AuditReadSummarizeAndSuggest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	lines := []string{
		`{"tool":"bash","target":"git status","decision":"ask","userChoice":"yes"}`,
		`{"tool":"bash","target":"git status","decision":"ask","userChoice":"always"}`,
		`{"tool":"bash","target":"git status -s","decision":"ask","userChoice":"persist"}`,
		`{"tool":"bash","target":"rm -rf build","decision":"ask","userChoice":"yes"}`,
		`{"tool":"bash","target":"rm -rf /","decision":"ask","userChoice":"persist"}`,
		`{"tool":"bash","target":"git push --force origin main","decision":"ask","userChoice":"yes"}`,
		`{"tool":"write_file","target":"src/a.go","decision":"ask","userChoice":"yes"}`,
		`{"tool":"write_file","target":"src/b.go","decision":"ask","userChoice":"yes"}`,
		`{"tool":"write_file","target":"src/c.go","decision":"ask","userChoice":"always"}`,
		`{"tool":"write_file","target":".env","decision":"ask","userChoice":"yes"}`,
		`{"tool":"write_file","target":".env","decision":"ask","userChoice":"yes"}`,
		`{"tool":"write_file","target":".env","decision":"ask","userChoice":"yes"}`,
		`{"tool":"bash","target":"go test ./...","decision":"ask","userChoice":"yes","tainted":true}`,
		`{"tool":"bash","target":"go test ./...","decision":"ask","userChoice":"yes","tainted":true}`,
		`{"tool":"bash","target":"go test ./...","decision":"ask","userChoice":"yes","tainted":true}`,
		`not-json`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, malformed, err := ReadAuditEntries(path)
	if err != nil || len(entries) != 15 || malformed != 1 {
		t.Fatalf("read: entries=%d malformed=%d err=%v", len(entries), malformed, err)
	}
	sum := SummarizeAudit(entries)
	if sum.Total != 15 || sum.ByTool["bash"] == 0 || sum.ByDecision["ask"] != 15 || sum.ByUserChoice["yes"] == 0 {
		t.Fatalf("summary wrong: %+v", sum)
	}
	sugg, sum2, malformed2, err := SuggestAllowRulesFromFile(path, 3)
	if err != nil || malformed2 != 1 || sum2.Total != 15 {
		t.Fatalf("suggest from file: %v %+v", err, sugg)
	}
	if len(sugg) != 2 {
		t.Fatalf("expected bash git status + write src rule, got %+v", sugg)
	}
	labels := map[string]int{}
	for _, s := range sugg {
		labels[s.Rule.Label] = s.Approvals
		if s.Rule.Effect != EffectAllow {
			t.Errorf("suggestion not allow: %+v", s.Rule)
		}
	}
	if labels["bash:git status*"] < 3 && labels["bash:git status"] < 3 {
		t.Errorf("git status suggestion missing: %+v", sugg)
	}
	if labels["write:src/**"] != 3 {
		t.Errorf("write src suggestion missing: %+v", sugg)
	}
	for _, s := range sugg {
		if strings.Contains(s.Rule.Label, "rm") || strings.Contains(s.Rule.Label, "push") || strings.Contains(s.Rule.Label, ".env") || strings.Contains(s.Rule.Label, "go test") {
			t.Errorf("unsafe suggestion leaked: %+v", s)
		}
	}
	if md := RenderAllowSuggestions(sugg); !strings.Contains(md, "allow:") {
		t.Fatalf("render suggestions wrong: %q", md)
	}
}
