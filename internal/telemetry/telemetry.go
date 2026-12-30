// Package telemetry provides strictly opt-in, local-only usage counters.
// Nothing is ever uploaded: events are appended to a JSONL file inside the
// Forge data directory so users can inspect or share them deliberately.
package telemetry

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

const (
	maxEventsBytes = 5 << 20
	configName     = "telemetry.json"
)

type localConfig struct {
	Enabled bool `json:"enabled"`
}

// Event is one local telemetry record. It never contains prompts, file
// contents, paths, or credentials.
type Event struct {
	Time    string         `json:"time"`
	Version string         `json:"version"`
	OS      string         `json:"os"`
	Arch    string         `json:"arch"`
	Event   string         `json:"event"`
	Fields  map[string]any `json:"fields,omitempty"`
}

func configPath(dataDir string) string { return filepath.Join(dataDir, configName) }
func eventPath(dataDir string) string  { return filepath.Join(dataDir, "telemetry", "events.jsonl") }

type enabledCacheEntry struct {
	enabled bool
	modTime time.Time
	size    int64
	env     string
}

var (
	enabledMu    sync.RWMutex
	enabledCache = map[string]enabledCacheEntry{}
	recordMu     sync.Mutex
)

// Enabled reports whether local telemetry is on. The environment variable
// FORGE_TELEMETRY=1/0 overrides the persisted setting. Persisted state is
// cached by config file mtime/size so hot Record paths avoid re-reading JSON.
func Enabled(dataDir string) bool {
	env := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_TELEMETRY")))
	switch env {
	case "1", "on", "true", "yes":
		return true
	case "0", "off", "false", "no":
		return false
	}
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	info, err := os.Stat(configPath(dataDir))
	if err != nil {
		enabledMu.Lock()
		delete(enabledCache, dataDir)
		enabledMu.Unlock()
		return false
	}
	enabledMu.RLock()
	entry, ok := enabledCache[dataDir]
	enabledMu.RUnlock()
	if ok && entry.modTime.Equal(info.ModTime()) && entry.size == info.Size() && entry.env == env {
		return entry.enabled
	}
	raw, err := os.ReadFile(configPath(dataDir))
	if err != nil {
		return false
	}
	var cfg localConfig
	enabled := json.Unmarshal(raw, &cfg) == nil && cfg.Enabled
	enabledMu.Lock()
	enabledCache[dataDir] = enabledCacheEntry{enabled: enabled, modTime: info.ModTime(), size: info.Size(), env: env}
	enabledMu.Unlock()
	return enabled
}

// Decided reports whether the user has already made an explicit choice: the
// FORGE_TELEMETRY override counts, as does a persisted on/off file written by
// `forge telemetry on|off`, /telemetry, or the first-run question. Without a
// data directory the choice cannot be persisted, so nothing is ever asked.
func Decided(dataDir string) bool {
	if strings.TrimSpace(os.Getenv("FORGE_TELEMETRY")) != "" {
		return true
	}
	if strings.TrimSpace(dataDir) == "" {
		return true
	}
	_, err := os.Stat(configPath(dataDir))
	return err == nil
}

// AskFirstRun asks the one-time opt-in question on a fresh install and persists
// the answer either way, so it never nags again. It returns true when it asked.
// The reader is consumed one byte at a time so a typed answer cannot swallow
// input meant for the prompt that follows.
func AskFirstRun(in io.Reader, out io.Writer, dataDir string) bool {
	if Decided(dataDir) {
		return false
	}
	fmt.Fprint(out, i18n.T("Forge 只在本机记录匿名使用计数（耗时、工具调用次数等，不含提示词/路径/密钥），绝不上传。\n"))
	fmt.Fprint(out, i18n.T("是否开启本地遥测？[y/N] "))
	on := isAffirmative(readAnswerLine(in))
	if err := SetEnabled(dataDir, on); err != nil {
		fmt.Fprintf(out, i18n.T("\n无法保存选择：%v\n"), err)
		return true
	}
	if on {
		fmt.Fprint(out, i18n.T("\n✓ 已开启本地遥测，可随时用 `forge telemetry off` 关闭\n"))
	} else {
		fmt.Fprint(out, i18n.T("\n已保持关闭，可随时用 `forge telemetry on` 开启\n"))
	}
	return true
}

func isAffirmative(ans string) bool {
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes", "是", "开", "1", "on":
		return true
	}
	return false
}

// readAnswerLine reads up to the next newline without buffering past it.
func readAnswerLine(in io.Reader) string {
	if in == nil {
		return ""
	}
	var sb strings.Builder
	buf := make([]byte, 1)
	for sb.Len() < 64 {
		n, err := in.Read(buf)
		if n > 0 {
			if buf[0] == '\n' || buf[0] == '\r' {
				break
			}
			sb.WriteByte(buf[0])
		}
		if err != nil {
			break
		}
	}
	return sb.String()
}

// SetEnabled persists the opt-in choice (mode 0600).
func SetEnabled(dataDir string, on bool) error {
	if strings.TrimSpace(dataDir) == "" {
		return fmt.Errorf("未设置 DataDir")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(localConfig{Enabled: on}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(configPath(dataDir), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	enabledMu.Lock()
	delete(enabledCache, dataDir)
	enabledMu.Unlock()
	return nil
}

func sanitizeFields(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "prompt") || strings.Contains(lk, "content") ||
			strings.Contains(lk, "message") || strings.Contains(lk, "path") ||
			strings.Contains(lk, "secret") || strings.Contains(lk, "key") ||
			strings.Contains(lk, "query") {
			continue
		}
		if strings.Contains(lk, "token") && !isTokenCountField(lk, v) {
			continue
		}
		switch val := v.(type) {
		case bool, int, int64, float64, float32:
			out[k] = val
		case string:
			if len([]rune(val)) > 120 {
				continue
			}
			out[k] = val
		default:
			// Drop nested structures rather than risk leaking turn data.
		}
	}
	return out
}

// isTokenCountField permits numeric token accounting fields (e.g. tokens=120,
// input_tokens=80, tokenCount=12) while continuing to drop credential-like
// token fields (access_token, authToken, string-valued token, ...).
func isTokenCountField(lk string, v any) bool {
	switch v.(type) {
	case int, int64, float64, float32:
	default:
		return false
	}
	if lk == "token" || lk == "tokens" || lk == "tokencount" || lk == "token_count" {
		return true
	}
	for _, suffix := range []string{"_tokens", "_token_count", "_tokencount", "tokens"} {
		if strings.HasSuffix(lk, suffix) {
			if strings.Contains(lk, "access") || strings.Contains(lk, "auth") || strings.Contains(lk, "refresh") ||
				strings.Contains(lk, "session") || strings.Contains(lk, "api") || strings.Contains(lk, "bearer") ||
				strings.Contains(lk, "secret") {
				return false
			}
			return true
		}
	}
	return false
}

func rotateIfNeeded(dataDir string) {
	path := eventPath(dataDir)
	info, err := os.Stat(path)
	if err != nil || info.Size() < maxEventsBytes {
		return
	}
	_ = os.Remove(path + ".1")
	_ = os.Rename(path, path+".1")
}

// Record appends an event when telemetry is enabled. All failures are silent so
// telemetry can never affect a turn.
func Record(dataDir, event string, fields map[string]any) error {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(event) == "" || !Enabled(dataDir) {
		return nil
	}
	recordMu.Lock()
	defer recordMu.Unlock()
	dir := filepath.Dir(eventPath(dataDir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rotateIfNeeded(dataDir)
	ev := Event{
		Time:    time.Now().UTC().Format(time.RFC3339),
		Version: forgeversion.Get(),
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
		Event:   event,
		Fields:  sanitizeFields(fields),
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(eventPath(dataDir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// Summary returns the number of recorded events and the current file size.
func Summary(dataDir string) (events int, bytes int64, err error) {
	if strings.TrimSpace(dataDir) == "" {
		return 0, 0, nil
	}
	path := eventPath(dataDir)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			events++
		}
	}
	return events, info.Size(), sc.Err()
}

// ReadAll returns every recorded event, newest last.
func ReadAll(dataDir string) ([]Event, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(eventPath(dataDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Event
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev Event
		if json.Unmarshal([]byte(line), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out, nil
}

// Export writes all events as pretty JSON to the given path (use "-" for
// stdout is handled by the caller).
func Export(dataDir, path string) error {
	events, err := ReadAll(dataDir)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(events, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}
