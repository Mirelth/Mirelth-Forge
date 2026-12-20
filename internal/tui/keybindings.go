package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

const keybindingsFileName = "keybindings.json"

type keyActionSpec struct {
	ID       string
	Defaults []string
	DescKey  string
}

var keyActionOrder = []keyActionSpec{
	{ID: "mode.cycle", Defaults: []string{"shift+tab", "ctrl+p"}, DescKey: "循环切换模式（build → plan → ask → auto）"},
	{ID: "tools.toggle_defer", Defaults: []string{"ctrl+f"}, DescKey: "切换工具延迟加载 / 展开全部"},
	{ID: "setup.open", Defaults: []string{"ctrl+g"}, DescKey: "打开环境配置向导"},
	{ID: "colony.hub", Defaults: []string{"alt+a"}, DescKey: "打开 Colony 蚁群监控台"},
	{ID: "todo.panel", Defaults: []string{"alt+t"}, DescKey: "打开 / 关闭交互式任务清单面板"},
	{ID: "trace.toggle", Defaults: []string{"alt+e"}, DescKey: "展开 / 收起已完成回合的思考与工具轨迹"},
	{ID: "reply.copy", Defaults: []string{"ctrl+y"}, DescKey: "复制最新一条助手回复到剪贴板"},
	{ID: "history.search", Defaults: []string{"ctrl+r"}, DescKey: "模糊搜索历史输入记录"},
	{ID: "transcript.find", Defaults: []string{"ctrl+s"}, DescKey: "在当前对话内容中搜索关键词"},
	{ID: "model.cycle", Defaults: []string{"alt+p"}, DescKey: "快速轮切当前服务商常用模型"},
	{ID: "thoughts.toggle", Defaults: []string{"ctrl+t"}, DescKey: "展开 / 收起思考过程"},
	{ID: "tool_output.toggle", Defaults: []string{"ctrl+o"}, DescKey: "展开 / 折叠长工具输出"},
	{ID: "screen.clear", Defaults: []string{"ctrl+l"}, DescKey: "清空屏幕显示（保留会话树）"},
	{ID: "mouse.toggle", Defaults: []string{"alt+m"}, DescKey: "切换鼠标滚轮捕获 / 终端原生划选"},
	{ID: "editor.open", Defaults: []string{"ctrl+x"}, DescKey: "唤起外部 $EDITOR 编辑长提示词"},
}

// KeyBindings maps terminal key events to configurable global TUI actions.
type KeyBindings struct {
	byKey      map[KeyKind]string
	byAction   map[string][]string
	SourcePath string
}

var chordToKeyKind = map[string]KeyKind{
	"shift+tab": KeyShiftTab,
	"ctrl+a":    KeyCtrlA,
	"ctrl+c":    KeyCtrlC,
	"ctrl+d":    KeyCtrlD,
	"ctrl+e":    KeyCtrlE,
	"ctrl+f":    KeyCtrlF,
	"ctrl+g":    KeyCtrlG,
	"ctrl+k":    KeyCtrlK,
	"ctrl+l":    KeyCtrlL,
	"ctrl+o":    KeyCtrlO,
	"ctrl+p":    KeyCtrlP,
	"ctrl+r":    KeyCtrlR,
	"ctrl+s":    KeyCtrlS,
	"ctrl+t":    KeyCtrlT,
	"ctrl+u":    KeyCtrlU,
	"ctrl+v":    KeyCtrlV,
	"ctrl+w":    KeyCtrlW,
	"ctrl+x":    KeyCtrlX,
	"ctrl+y":    KeyCtrlY,
	"ctrl+z":    KeyCtrlZ,
	"alt+a":     KeyAltA,
	"alt+e":     KeyAltE,
	"alt+m":     KeyAltM,
	"alt+p":     KeyAltP,
	"alt+t":     KeyAltT,
}

func parseKeyChord(chord string) (KeyKind, bool) {
	norm := strings.ToLower(strings.Join(strings.Fields(chord), ""))
	k, ok := chordToKeyKind[norm]
	return k, ok
}

func normalizeChord(chord string) string {
	return strings.ToLower(strings.Join(strings.Fields(chord), ""))
}

func DefaultKeyBindings() *KeyBindings {
	kb := &KeyBindings{
		byKey:    map[KeyKind]string{},
		byAction: map[string][]string{},
	}
	for _, spec := range keyActionOrder {
		cp := append([]string(nil), spec.Defaults...)
		kb.byAction[spec.ID] = cp
		for _, ch := range cp {
			if kk, ok := parseKeyChord(ch); ok {
				kb.byKey[kk] = spec.ID
			}
		}
	}
	return kb
}

func (kb *KeyBindings) ActionFor(k KeyKind) string {
	if kb == nil || kb.byKey == nil {
		return ""
	}
	return kb.byKey[k]
}

func actionForKey(m *Model, k KeyKind) string {
	if m != nil && m.Bindings != nil {
		return m.Bindings.ActionFor(k)
	}
	return DefaultKeyBindings().ActionFor(k)
}

func keybindingsPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, keybindingsFileName)
}

func (kb *KeyBindings) setAction(actionID string, chords []string) error {
	// Remove previous bindings for this action
	for _, old := range kb.byAction[actionID] {
		if kk, ok := parseKeyChord(old); ok && kb.byKey[kk] == actionID {
			delete(kb.byKey, kk)
		}
	}
	clean := make([]string, 0, len(chords))
	for _, raw := range chords {
		norm := normalizeChord(raw)
		if norm == "" {
			continue
		}
		kk, ok := parseKeyChord(norm)
		if !ok {
			return fmt.Errorf(i18n.T("不支持的快捷键组合：%s"), raw)
		}
		// Unbind any previous owner of this chord so user overrides win cleanly.
		if prev := kb.byKey[kk]; prev != "" && prev != actionID {
			kept := make([]string, 0, len(kb.byAction[prev]))
			for _, pc := range kb.byAction[prev] {
				if normalizeChord(pc) != norm {
					kept = append(kept, pc)
				}
			}
			kb.byAction[prev] = kept
		}
		kb.byKey[kk] = actionID
		clean = append(clean, norm)
	}
	kb.byAction[actionID] = clean
	return nil
}

// LoadKeyBindings loads defaults and overlays optional <dataDir>/keybindings.json.
func LoadKeyBindings(dataDir string) (*KeyBindings, error) {
	kb := DefaultKeyBindings()
	p := keybindingsPath(dataDir)
	if p == "" {
		return kb, nil
	}
	kb.SourcePath = p
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return kb, nil
		}
		return kb, err
	}
	var overrides map[string]any
	if err := json.Unmarshal(raw, &overrides); err != nil {
		return kb, fmt.Errorf(i18n.T("解析 keybindings.json 失败：%w"), err)
	}
	valid := map[string]bool{}
	for _, s := range keyActionOrder {
		valid[s.ID] = true
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, action := range keys {
		if !valid[action] {
			continue
		}
		val := overrides[action]
		switch v := val.(type) {
		case string:
			if strings.TrimSpace(v) == "" {
				_ = kb.setAction(action, nil)
			} else if err := kb.setAction(action, []string{v}); err != nil {
				return kb, err
			}
		case []any:
			var list []string
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return kb, fmt.Errorf(i18n.T("动作 %s 的快捷键配置必须是字符串或字符串数组"), action)
				}
				list = append(list, s)
			}
			if err := kb.setAction(action, list); err != nil {
				return kb, err
			}
		case nil:
			_ = kb.setAction(action, nil)
		default:
			return kb, fmt.Errorf(i18n.T("动作 %s 的快捷键配置必须是字符串或字符串数组"), action)
		}
	}
	return kb, nil
}

// WriteSampleKeyBindings writes a clean default <dataDir>/keybindings.json.
func WriteSampleKeyBindings(dataDir string) (string, error) {
	p := keybindingsPath(dataDir)
	if p == "" {
		return "", fmt.Errorf("%s", i18n.T("未配置 DataDir，无法写入 keybindings.json"))
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	sample := map[string]any{}
	for _, spec := range keyActionOrder {
		if len(spec.Defaults) == 1 {
			sample[spec.ID] = spec.Defaults[0]
		} else {
			sample[spec.ID] = spec.Defaults
		}
	}
	data, err := json.MarshalIndent(sample, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// FormatKeyBindings renders the active action-to-chord table and config path.
func FormatKeyBindings(kb *KeyBindings) string {
	if kb == nil {
		kb = DefaultKeyBindings()
	}
	var sb strings.Builder
	sb.WriteString(i18n.T("当前快捷键绑定（支持在 keybindings.json 中自定义，改完执行 /reload 热重载）："))
	for _, spec := range keyActionOrder {
		chords := kb.byAction[spec.ID]
		chordStr := i18n.T("(未绑定)")
		if len(chords) > 0 {
			chordStr = strings.Join(chords, " / ")
		}
		fmt.Fprintf(&sb, "\n  %-20s %-20s %s", spec.ID, chordStr, i18n.T(spec.DescKey))
	}
	if kb.SourcePath != "" {
		fmt.Fprintf(&sb, i18n.T("\n配置文件：%s（运行 /keybindings init 可生成模板）"), kb.SourcePath)
	}
	return sb.String()
}
