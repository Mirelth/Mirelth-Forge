package security

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestM41IrreversibleActionDetection(t *testing.T) {
	blocked := []string{
		"rm -rf build",
		"sudo rm -fr /tmp/x",
		"git push --force origin main",
		"git push -f origin feature",
		"git reset --hard HEAD~1",
		"git clean -fd",
		"psql -c 'DROP TABLE users'",
		"mysql -e 'TRUNCATE TABLE logs'",
		"kubectl delete pod api-1",
		"terraform destroy -auto-approve",
		"npm publish",
		"cargo publish",
		"gh release create v1.0",
		"docker push org/app:latest",
		"curl -X POST https://api.example.com/items -d '{}'",
		"curl --request DELETE https://api.example.com/items/1",
		"wget --post-data='a=1' https://example.com",
		// Quoted/subshell/interpreter payloads must not hide destructive commands.
		"sh -c 'rm -rf /'",
		"bash -c \"rm -fr build\"",
		"$(rm -rf /tmp/x)",
		"python3 -c \"import shutil; shutil.rmtree('/tmp/x')\"",
		"node -e \"require('fs').rmSync('dist',{recursive:true})\"",
		"find . -name '*.tmp' -delete",
		"dd if=/dev/zero of=/dev/sda",
		"mkfs.ext4 /dev/sdb",
	}
	for _, cmd := range blocked {
		if ok, reason := IrreversibleAction("bash", map[string]any{"command": cmd}); !ok {
			t.Errorf("command %q should be classified irreversible (reason=%q)", cmd, reason)
		}
	}
	safe := []string{
		"ls -la",
		"git status",
		"git push origin feature",
		"git log --oneline -5",
		"go test ./...",
		"curl https://example.com/api",
		"rm file.txt",
		"echo 'git reset --hard'",
		"python3 script.py",
		"node build.js",
	}
	for _, cmd := range safe {
		if ok, reason := IrreversibleAction("bash", map[string]any{"command": cmd}); ok {
			t.Errorf("command %q should not be irreversible (reason=%q)", cmd, reason)
		}
	}
	if ok, _ := IrreversibleAction("mcp__db__drop_table", nil); !ok {
		t.Fatal("destructive MCP tool should be irreversible")
	}
	if ok, _ := IrreversibleAction("read_file", map[string]any{"path": "x"}); ok {
		t.Fatal("read_file must not be irreversible")
	}
}

func TestM41AutoAndYesStillStopOnIrreversible(t *testing.T) {
	for _, mode := range []config.ApprovalMode{config.ApprovalNever, config.ApprovalWrites} {
		pol := NewPolicy(mode)
		// Even an explicit allow rule cannot bypass the stop layer.
		pol.Remember(ApprovalRule{Tool: "bash", Pattern: "git push*", Effect: EffectAllow})
		pol.Remember(ApprovalRule{Tool: "bash", Pattern: "rm*", Effect: EffectAllow})
		for _, cmd := range []string{"git push --force origin main", "rm -rf build/", "kubectl delete deployment api"} {
			dec, rule := pol.Evaluate("bash", map[string]any{"command": cmd}, false)
			if dec != DecisionAsk {
				t.Fatalf("mode=%s cmd=%q decision=%v, want ask (rule=%+v)", mode, cmd, dec, rule)
			}
			if rule == nil || !strings.HasPrefix(rule.Label, "irreversible:") {
				t.Fatalf("mode=%s cmd=%q expected irreversible rule label, got %+v", mode, cmd, rule)
			}
			if !pol.Needs("bash", map[string]any{"command": cmd}, false) {
				t.Fatalf("Needs must report confirmation required for %q in %s", cmd, mode)
			}
		}
		// Non-irreversible commands still follow the normal mode behavior.
		want := DecisionAsk
		if mode == config.ApprovalNever {
			want = DecisionAllow
		}
		if dec, _ := pol.Evaluate("bash", map[string]any{"command": "git status"}, false); dec != want {
			t.Fatalf("mode=%s benign command decision=%v, want %v", mode, dec, want)
		}
	}
	// Explicit deny still wins over the independent stop layer.
	deny := NewPolicy(config.ApprovalNever)
	deny.Remember(ApprovalRule{Tool: "bash", Pattern: "kubectl delete*", Effect: EffectDeny})
	if dec, _ := deny.Evaluate("bash", map[string]any{"command": "kubectl delete pod x"}, false); dec != DecisionDeny {
		t.Fatalf("explicit deny must win, got %v", dec)
	}
}
