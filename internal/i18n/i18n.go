// Package i18n provides the minimal runtime localization layer used by the
// terminal UI and the interactive slash-command surface.
//
// Translations are keyed by the Chinese source string. That keeps call sites
// readable (`i18n.T("读取失败：%v", err)`), lets untranslated strings fall back
// to Chinese instead of showing empty text, and makes it obvious in review when
// a new user-facing string still needs an English entry.
//
// `zh-CN` is the source locale: its catalog maps every key to itself, so it can
// be derived from the en-US key set at startup instead of embedding a second
// 100+ KB identity table. en-US.json holds the keys (Chinese source strings) and
// their English translations. Both Catalog(ZH) and Catalog(EN) remain available.
package i18n

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Lang is a supported locale identifier.
type Lang string

const (
	ZH Lang = "zh"
	EN Lang = "en"
)

const (
	configName = "language.json"
)

//go:embed locales/en-US.json.gz
var localeFS embed.FS

var (
	mu       sync.RWMutex
	current  = ZH
	catalogs = map[Lang]map[string]string{}
)

func init() {
	gz, err := localeFS.ReadFile("locales/en-US.json.gz")
	if err != nil {
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		return
	}
	var en map[string]string
	if json.Unmarshal(raw, &en) != nil {
		return
	}
	zh := make(map[string]string, len(en))
	for k := range en {
		zh[k] = k
	}
	catalogs[ZH] = zh
	catalogs[EN] = en
	current = Detect("")
}

// Normalize maps user input ("zh-CN", "en_US", "English") onto a supported
// locale, or returns "" when it is not recognized.
func Normalize(raw string) Lang {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "zh"), s == "cn", s == "chinese", s == "中文":
		return ZH
	case strings.HasPrefix(s, "en"), s == "english":
		return EN
	}
	return ""
}

// Detect resolves the locale from FORGE_LANG, then the persisted choice in
// dataDir, defaulting to Chinese (the source language). It deliberately does
// not read the process locale, so behaviour is predictable in scripts and CI;
// `auto` opts into the system locale explicitly.
func Detect(dataDir string) Lang {
	if l := Normalize(os.Getenv("FORGE_LANG")); l != "" {
		return l
	}
	if l := persisted(dataDir); l != "" {
		return l
	}
	return ZH
}

// DetectSystem is Detect plus the process locale (LC_ALL, LC_MESSAGES, LANG),
// used by `/language auto` and `forge language auto`. Process locale wins over
// any previously persisted manual choice so `auto` always follows the OS.
func DetectSystem(dataDir string) Lang {
	if l := Normalize(os.Getenv("FORGE_LANG")); l != "" {
		return l
	}
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if l := Normalize(os.Getenv(key)); l != "" {
			return l
		}
	}
	if l := persisted(dataDir); l != "" {
		return l
	}
	return ZH
}

func configPath(dataDir string) string { return filepath.Join(dataDir, configName) }

func persisted(dataDir string) Lang {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	raw, err := os.ReadFile(configPath(dataDir))
	if err != nil {
		return ""
	}
	var cfg struct {
		Language string `json:"language"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return Normalize(cfg.Language)
}

// Init applies the detected locale. Call it once the data directory is known.
func Init(dataDir string) { SetLang(Detect(dataDir)) }

// SetLang switches the active locale. It never fails: unknown values fall back
// to Chinese.
func SetLang(l Lang) {
	if Normalize(string(l)) == "" {
		l = ZH
	}
	mu.Lock()
	current = Normalize(string(l))
	mu.Unlock()
}

// Current returns the active locale.
func Current() Lang {
	mu.RLock()
	defer mu.RUnlock()
	return current
}

// Persist remembers the choice in <dataDir>/language.json (mode 0600).
func Persist(dataDir string, l Lang) error {
	if strings.TrimSpace(dataDir) == "" {
		return fmt.Errorf("未设置 DataDir")
	}
	if Normalize(string(l)) == "" {
		return fmt.Errorf("不支持的语言：%s", l)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(struct {
		Language string `json:"language"`
	}{Language: string(Normalize(string(l)))}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(configPath(dataDir), append(raw, '\n'), 0o600)
}

// Translate returns the localized form of src, or src when no translation is
// registered for the active locale.
func Translate(src string) string {
	if src == "" {
		return src
	}
	mu.RLock()
	l := current
	m := catalogs[l]
	mu.RUnlock()
	if l == ZH || m == nil {
		return src
	}
	if v, ok := m[src]; ok && v != "" {
		return v
	}
	return src
}

// T translates src and, when args are supplied, formats it like fmt.Sprintf.
// The format string is translated first so verb order can differ per language.
func T(src string, args ...any) string {
	out := Translate(src)
	if len(args) == 0 {
		return out
	}
	return fmt.Sprintf(out, args...)
}

// Block translates a multi-line block one line at a time, preserving the line
// structure. Used for the `/help` text, where each line is its own catalog key.
func Block(src string) string {
	if !strings.Contains(src, "\n") {
		return Translate(src)
	}
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines[i] = Translate(line)
	}
	return strings.Join(lines, "\n")
}

// Keys returns every key registered for the active locale's catalog. It is used
// by tests and by `forge language --list`.
func Keys() []string {
	mu.RLock()
	defer mu.RUnlock()
	m := catalogs[ZH]
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Catalog returns a copy of the catalog for a locale (nil when unavailable).
func Catalog(l Lang) map[string]string {
	mu.RLock()
	defer mu.RUnlock()
	m := catalogs[Normalize(string(l))]
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
