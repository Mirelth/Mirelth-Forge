package i18n

import (
	"bytes"
	"compress/gzip"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func TestNormalize(t *testing.T) {
	cases := map[string]Lang{
		"":        "",
		"zh":      ZH,
		"zh-CN":   ZH,
		"zh_CN":   ZH,
		"cn":      ZH,
		"中文":      ZH,
		"en":      EN,
		"en-US":   EN,
		"en_GB":   EN,
		"english": EN,
		"fr":      "",
		"de-DE":   "",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTranslateAndFallback(t *testing.T) {
	prev := Current()
	defer SetLang(prev)

	SetLang(ZH)
	if got := T("退出 Forge"); got != "退出 Forge" {
		t.Fatalf("zh should be identity, got %q", got)
	}
	SetLang(EN)
	if got := T("退出 Forge"); got != "Exit Forge" {
		t.Fatalf("en translation = %q", got)
	}
	if got := T("这个字符串还没有译文"); got != "这个字符串还没有译文" {
		t.Fatalf("missing key should fall back to source, got %q", got)
	}
	if got := T("已恢复会话 %s (%s)", "s1", "main"); got != "Resumed session s1 (main)" {
		t.Fatalf("formatted translation = %q", got)
	}
}

func TestBlockTranslatesLineByLine(t *testing.T) {
	prev := Current()
	defer SetLang(prev)
	SetLang(EN)
	src := "  /quit                       退出\n\n  第二行未收录"
	got := Block(src)
	if !strings.Contains(got, "exit") {
		t.Fatalf("first line not translated: %q", got)
	}
	if !strings.Contains(got, "第二行未收录") {
		t.Fatalf("unknown line should fall back: %q", got)
	}
	if !strings.Contains(got, "\n\n") {
		t.Fatalf("line structure not preserved: %q", got)
	}
}

func TestDetectHonoursEnvAndPersistedChoice(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "")

	if got := Detect(dir); got != ZH {
		t.Fatalf("default = %q, want zh", got)
	}
	if err := Persist(dir, EN); err != nil {
		t.Fatalf("Persist: %v", err)
	}
	if got := Detect(dir); got != EN {
		t.Fatalf("persisted choice ignored: %q", got)
	}
	t.Setenv("FORGE_LANG", "zh")
	if got := Detect(dir); got != ZH {
		t.Fatalf("FORGE_LANG should win: %q", got)
	}
	t.Setenv("FORGE_LANG", "")
	t.Setenv("LANG", "en_US.UTF-8")
	if got := Detect(""); got != ZH {
		t.Fatalf("Detect must stay deterministic, got %q", got)
	}
	if got := DetectSystem(""); got != EN {
		t.Fatalf("DetectSystem should follow the process locale, got %q", got)
	}
}

func TestPersistedFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	if err := Persist(dir, EN); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Errorf("language file is too permissive: %v", info.Mode().Perm())
	}
}

func TestCatalogsAreCompleteAndConsistent(t *testing.T) {
	zh, en := Catalog(ZH), Catalog(EN)
	if len(zh) == 0 || len(en) == 0 {
		t.Fatal("catalogs not embedded")
	}
	if len(zh) != len(en) {
		t.Fatalf("catalog size mismatch: zh=%d en=%d", len(zh), len(en))
	}
	verbRe := regexp.MustCompile(`%[-+ #0-9.*]*[a-zA-Z%]`)
	for k, v := range zh {
		if v != k {
			t.Errorf("zh catalog is not identity for %q", k)
		}
		e, ok := en[k]
		if !ok {
			t.Errorf("missing en entry for %q", k)
			continue
		}
		if e == "" {
			t.Errorf("empty en entry for %q", k)
		}
		a, b := verbRe.FindAllString(k, -1), verbRe.FindAllString(e, -1)
		if strings.Join(a, "|") != strings.Join(b, "|") {
			t.Errorf("format verbs differ for %q:\n zh %v\n en %v", k, a, b)
		}
	}
}

func TestDetectSystemFollowsProcessLocaleOverPersisted(t *testing.T) {
	dir := t.TempDir()
	if err := Persist(dir, ZH); err != nil {
		t.Fatalf("Persist: %v", err)
	}
	t.Setenv("FORGE_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "en_US.UTF-8")
	if got := DetectSystem(dir); got != EN {
		t.Fatalf("DetectSystem should prefer OS locale over persisted choice, got %q want %q", got, EN)
	}
}

// TestSourcesAreCovered is the guard that keeps the catalogs honest: every
// Chinese literal in the localized surface must have a catalog entry. Adding a
// string without a translation fails the build instead of silently shipping
// Chinese text in English mode.
func TestSourcesAreCovered(t *testing.T) {
	tuiFiles, _ := filepath.Glob("../tui/*.go")
	ternFiles, _ := filepath.Glob("../ternui/*.go")
	var files []string
	for _, f := range append(tuiFiles, ternFiles...) {
		if !strings.HasSuffix(f, "_test.go") {
			files = append(files, f)
		}
	}
	files = append(files, "../runtime/cli.go")

	zh := Catalog(ZH)
	var missing []string
	for _, path := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			bl, ok := n.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(bl.Value)
			if err != nil {
				return true
			}
			if strings.HasPrefix(bl.Value, "`") {
				for _, line := range strings.Split(val, "\n") {
					if strings.TrimSpace(line) != "" && hasHan(line) {
						if _, ok := zh[line]; !ok {
							missing = append(missing, filepath.Base(path)+": "+line)
						}
					}
				}
				return true
			}
			if hasHan(val) {
				if _, ok := zh[val]; !ok {
					missing = append(missing, filepath.Base(path)+": "+val)
				}
			}
			return true
		})
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("%d untranslated string(s) (add them to locales):\n%s", len(missing), strings.Join(missing, "\n"))
	}
}

// TestEmbeddedCatalogMatchesSource guards against forgetting to regenerate
// locales/en-US.json.gz after editing locales/en-US.json.
func TestEmbeddedCatalogMatchesSource(t *testing.T) {
	gz, err := localeFS.ReadFile("locales/en-US.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("locales/en-US.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(src) {
		t.Fatal("locales/en-US.json.gz is stale; regenerate with: python -c \"import gzip; d=open('locales/en-US.json','rb').read(); open('locales/en-US.json.gz','wb').write(gzip.compress(d,9,mtime=0))\"")
	}
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
