package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

func TestSlashLanguageSwitchesWithoutRestart(t *testing.T) {
	t.Setenv("FORGE_LANG", "")
	prev := i18n.Current()
	defer i18n.SetLang(prev)

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	var pending []string
	i18n.SetLang(i18n.ZH)
	zhHelp, _ := ExecuteSlash(context.Background(), eng, "/help", &pending)
	if !strings.Contains(zhHelp, "交互命令") {
		t.Fatalf("zh help missing Chinese header: %q", zhHelp[:40])
	}

	out, _ := ExecuteSlash(context.Background(), eng, "/language", &pending)
	if !strings.Contains(out, "当前语言：zh") {
		t.Fatalf("/language status = %q", out)
	}
	out, _ = ExecuteSlash(context.Background(), eng, "/language en", &pending)
	if !strings.Contains(out, "Switched to en") {
		t.Fatalf("/language en = %q", out)
	}
	if i18n.Current() != i18n.EN {
		t.Fatalf("current locale = %q", i18n.Current())
	}

	enHelp, _ := ExecuteSlash(context.Background(), eng, "/help", &pending)
	if !strings.Contains(enHelp, "interactive commands") {
		t.Fatalf("en help not translated: %q", enHelp[:80])
	}
	if strings.Contains(enHelp, "交互命令") {
		t.Fatal("en help still contains Chinese header")
	}

	raw, err := os.ReadFile(filepath.Join(home, "language.json"))
	if err != nil || !strings.Contains(string(raw), "en") {
		t.Fatalf("language choice not persisted: %v %q", err, raw)
	}

	// Back to Chinese without a restart, and an invalid value is rejected.
	if out, _ := ExecuteSlash(context.Background(), eng, "/language zh", &pending); !strings.Contains(out, "已切换为 zh") {
		t.Fatalf("/language zh = %q", out)
	}
	if out, _ := ExecuteSlash(context.Background(), eng, "/language fr", &pending); !strings.Contains(out, "用法") {
		t.Fatalf("/language fr should show usage, got %q", out)
	}
}
