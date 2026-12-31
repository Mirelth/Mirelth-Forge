package tui

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

var testSetupConnection = probeSetupConnection

func probeSetupConnection(cfg config.Config) (string, error) {
	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if prov == "demo" || prov == "mock" {
		return i18n.T("离线演示模式可用"), nil
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return "", fmt.Errorf("%s", i18n.T("接口地址（Base URL）不能为空"))
	}
	client := &http.Client{Timeout: 5 * time.Second}
	tryURLs := []string{base + "/models", base}
	var lastErr error
	for _, u := range tryURLs {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if key := strings.TrimSpace(cfg.APIKey); key != "" {
			switch prov {
			case "anthropic":
				req.Header.Set("x-api-key", key)
				req.Header.Set("anthropic-version", "2023-06-01")
			case "gemini":
				req.Header.Set("x-goog-api-key", key)
			case "azure", "azure-openai":
				req.Header.Set("api-key", key)
			default:
				req.Header.Set("Authorization", "Bearer "+key)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return fmt.Sprintf(i18n.T("连接成功 (HTTP %d)"), resp.StatusCode), nil
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return "", fmt.Errorf(i18n.T("鉴权失败 (HTTP %d)，请检查 API Key"), resp.StatusCode)
		}
		if resp.StatusCode == 404 && u != base {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		return fmt.Sprintf(i18n.T("服务可达 (HTTP %d)"), resp.StatusCode), nil
	}
	return "", fmt.Errorf(i18n.T("连接失败：%v"), lastErr)
}

const (
	setupFieldProvider = iota
	setupFieldBaseURL
	setupFieldAPIKey
	setupFieldModel
	setupFieldContext
	setupFieldThinking
	setupFieldSaveKey
	setupFieldTest
	setupFieldConfirm
	setupFieldCount
)

type SetupState struct {
	Focus          int
	Cursor         int
	ProviderIdx    int
	BaseURL        string
	APIKey         string
	APIKeyTouched  bool
	ExistingHasKey bool
	Model          string
	ContextInput   string
	ThinkingIdx    int
	SaveCredential bool
	ErrMsg         string
	TestMsg        string
	TestOK         bool
	Testing        bool
	AsyncTest      func(config.Config)
	IsOnboarding   bool
}

func NewSetupState(cfg config.Config, onboarding bool) *SetupState {
	pIdx := 0
	for i, name := range config.ProviderOrder {
		if name == cfg.Provider {
			pIdx = i
			break
		}
	}
	tIdx := 2 // medium default
	for i, lvl := range config.ThinkingLevels {
		if lvl == cfg.ThinkingEffort {
			tIdx = i
			break
		}
	}
	ctxStr := config.FormatContextLength(cfg.ContextLength)
	return &SetupState{
		Focus:          setupFieldProvider,
		ProviderIdx:    pIdx,
		BaseURL:        cfg.BaseURL,
		APIKey:         cfg.APIKey,
		ExistingHasKey: cfg.APIKey != "",
		Model:          cfg.Model,
		ContextInput:   ctxStr,
		ThinkingIdx:    tIdx,
		SaveCredential: true,
		IsOnboarding:   onboarding,
	}
}

func (s *SetupState) ProviderName() string {
	if s.ProviderIdx < 0 || s.ProviderIdx >= len(config.ProviderOrder) {
		return "openai"
	}
	return config.ProviderOrder[s.ProviderIdx]
}

func (s *SetupState) ThinkingEffort() config.ThinkingEffort {
	if s.ThinkingIdx < 0 || s.ThinkingIdx >= len(config.ThinkingLevels) {
		return config.ThinkingMedium
	}
	return config.ThinkingLevels[s.ThinkingIdx]
}

func (s *SetupState) cycleProvider(step int, dataDir string) {
	n := len(config.ProviderOrder)
	s.ProviderIdx = ((s.ProviderIdx+step)%n + n) % n
	prov := s.ProviderName()
	if pr, ok := config.Presets[prov]; ok {
		s.BaseURL = pr.BaseURL
		s.Model = pr.Model
	}
	if !s.APIKeyTouched {
		s.APIKey = config.LoadCredential(dataDir, prov)
		s.ExistingHasKey = s.APIKey != ""
	}
	s.ErrMsg = ""
}

func (s *SetupState) cycleContext(step int) {
	cur, ok := config.ParseContextLength(s.ContextInput)
	idx := 2
	if ok {
		for i, preset := range config.ContextPresets {
			if preset == cur {
				idx = i
				break
			}
		}
	}
	n := len(config.ContextPresets)
	idx = ((idx+step)%n + n) % n
	s.ContextInput = config.FormatContextLength(config.ContextPresets[idx])
	s.ErrMsg = ""
}

func (s *SetupState) cycleThinking(step int) {
	n := len(config.ThinkingLevels)
	s.ThinkingIdx = ((s.ThinkingIdx+step)%n + n) % n
	s.ErrMsg = ""
}

// HandleKey updates setup wizard state. Returns (saved, closed).
func (s *SetupState) HandleKey(k KeyEvent, dataDir string) (bool, bool) {
	isInlineText := s.Focus == setupFieldBaseURL || s.Focus == setupFieldAPIKey || s.Focus == setupFieldModel
	runTest := func() {
		s.ErrMsg = ""
		if s.Testing {
			return
		}
		if s.AsyncTest != nil {
			s.Testing = true
			s.TestMsg = i18n.T("正在测试连接…")
			s.AsyncTest(s.BuildConfig(config.Config{}))
			return
		}
		msg, err := testSetupConnection(s.BuildConfig(config.Config{}))
		if err != nil {
			s.TestOK = false
			s.TestMsg = err.Error()
		} else {
			s.TestOK = true
			s.TestMsg = msg
		}
	}
	switch k.Kind {
	case KeyEsc:
		return false, true
	case KeyUp, KeyShiftTab:
		s.Focus = (s.Focus - 1 + setupFieldCount) % setupFieldCount
		s.resetCursorToEnd()
		s.ErrMsg = ""
		return false, false
	case KeyDown, KeyTab:
		s.Focus = (s.Focus + 1) % setupFieldCount
		s.resetCursorToEnd()
		s.ErrMsg = ""
		return false, false
	case KeyHome:
		if isInlineText {
			s.Cursor = 0
		}
		return false, false
	case KeyEnd:
		if isInlineText {
			s.resetCursorToEnd()
		}
		return false, false
	case KeyLeft:
		if isInlineText {
			s.clampCursor()
			if s.Cursor > 0 {
				s.Cursor--
			}
			return false, false
		}
		switch s.Focus {
		case setupFieldProvider:
			s.cycleProvider(-1, dataDir)
		case setupFieldContext:
			s.cycleContext(-1)
		case setupFieldThinking:
			s.cycleThinking(-1)
		case setupFieldSaveKey:
			s.SaveCredential = !s.SaveCredential
		}
		return false, false
	case KeyRight:
		if isInlineText {
			s.clampCursor()
			if n := len([]rune(s.focusedText())); s.Cursor < n {
				s.Cursor++
			}
			return false, false
		}
		switch s.Focus {
		case setupFieldProvider:
			s.cycleProvider(1, dataDir)
		case setupFieldContext:
			s.cycleContext(1)
		case setupFieldThinking:
			s.cycleThinking(1)
		case setupFieldSaveKey:
			s.SaveCredential = !s.SaveCredential
		}
		return false, false
	case KeyEnter:
		if s.Focus == setupFieldTest {
			runTest()
			return false, false
		}
		if s.Focus == setupFieldConfirm {
			if err := s.Validate(); err != "" {
				s.ErrMsg = err
				return false, false
			}
			return true, true
		}
		s.Focus = (s.Focus + 1) % setupFieldCount
		s.resetCursorToEnd()
		s.ErrMsg = ""
		return false, false
	case KeyBackspace:
		s.deleteAtCursor(false)
		return false, false
	case KeyDelete:
		s.deleteAtCursor(true)
		return false, false
	case KeyCtrlU:
		s.clearFocusedText()
		return false, false
	case KeyPaste:
		clean := strings.TrimSpace(strings.ReplaceAll(k.Text, "\n", ""))
		s.appendText(clean)
		return false, false
	case KeyRune:
		if k.Rune == ' ' && (s.Focus == setupFieldSaveKey || s.Focus == setupFieldTest || s.Focus == setupFieldConfirm) {
			if s.Focus == setupFieldSaveKey {
				s.SaveCredential = !s.SaveCredential
				return false, false
			}
			if s.Focus == setupFieldTest {
				runTest()
				return false, false
			}
			if err := s.Validate(); err != "" {
				s.ErrMsg = err
				return false, false
			}
			return true, true
		}
		s.appendText(string(k.Rune))
		return false, false
	}
	return false, false
}

func (s *SetupState) focusedText() string {
	switch s.Focus {
	case setupFieldBaseURL:
		return s.BaseURL
	case setupFieldAPIKey:
		return s.APIKey
	case setupFieldModel:
		return s.Model
	case setupFieldContext:
		return s.ContextInput
	default:
		return ""
	}
}

func (s *SetupState) setFocusedText(v string) {
	switch s.Focus {
	case setupFieldBaseURL:
		s.BaseURL = v
	case setupFieldAPIKey:
		s.APIKeyTouched = true
		s.APIKey = v
	case setupFieldModel:
		s.Model = v
	case setupFieldContext:
		s.ContextInput = v
	}
}

func (s *SetupState) clampCursor() {
	n := len([]rune(s.focusedText()))
	if s.Cursor < 0 {
		s.Cursor = 0
	}
	if s.Cursor > n {
		s.Cursor = n
	}
}

func (s *SetupState) resetCursorToEnd() {
	s.Cursor = len([]rune(s.focusedText()))
}

func (s *SetupState) appendText(txt string) {
	if txt == "" {
		return
	}
	s.ErrMsg = ""
	if s.Focus == setupFieldAPIKey && !s.APIKeyTouched && s.ExistingHasKey {
		// Replacing pre-filled secret cleanly when user starts typing/pasting
		s.APIKey = ""
		s.Cursor = 0
		s.APIKeyTouched = true
	}
	switch s.Focus {
	case setupFieldBaseURL, setupFieldAPIKey, setupFieldModel:
		rs := []rune(s.focusedText())
		s.clampCursor()
		ins := []rune(txt)
		next := make([]rune, 0, len(rs)+len(ins))
		next = append(next, rs[:s.Cursor]...)
		next = append(next, ins...)
		next = append(next, rs[s.Cursor:]...)
		s.setFocusedText(string(next))
		s.Cursor += len(ins)
	case setupFieldContext:
		s.ContextInput += txt
		s.resetCursorToEnd()
	}
}

func (s *SetupState) deleteAtCursor(forward bool) {
	switch s.Focus {
	case setupFieldBaseURL, setupFieldAPIKey, setupFieldModel:
		if s.Focus == setupFieldAPIKey && !s.APIKeyTouched {
			s.resetCursorToEnd()
		}
		rs := []rune(s.focusedText())
		s.clampCursor()
		if forward {
			if s.Cursor >= len(rs) {
				return
			}
			rs = append(rs[:s.Cursor], rs[s.Cursor+1:]...)
		} else {
			if s.Cursor == 0 {
				return
			}
			rs = append(rs[:s.Cursor-1], rs[s.Cursor:]...)
			s.Cursor--
		}
		s.setFocusedText(string(rs))
	case setupFieldContext:
		if forward {
			return
		}
		rs := []rune(s.ContextInput)
		if len(rs) > 0 {
			s.ContextInput = string(rs[:len(rs)-1])
		}
	}
}

func (s *SetupState) clearFocusedText() {
	switch s.Focus {
	case setupFieldBaseURL:
		s.BaseURL = ""
		s.Cursor = 0
	case setupFieldAPIKey:
		s.APIKeyTouched = true
		s.APIKey = ""
		s.Cursor = 0
	case setupFieldModel:
		s.Model = ""
		s.Cursor = 0
	case setupFieldContext:
		s.ContextInput = ""
		s.Cursor = 0
	}
}

func (s *SetupState) Validate() string {
	prov := s.ProviderName()
	if prov != "demo" && prov != "mock" {
		if strings.TrimSpace(s.BaseURL) == "" {
			return i18n.T("接口地址（Base URL）不能为空")
		}
		if strings.TrimSpace(s.Model) == "" {
			return i18n.T("模型名称不能为空")
		}
		lowURL := strings.ToLower(strings.TrimSpace(s.BaseURL))
		isLocal := prov == "ollama" ||
			strings.HasPrefix(lowURL, "http://localhost") ||
			strings.HasPrefix(lowURL, "http://127.0.0.1") ||
			strings.HasPrefix(lowURL, "http://[::1]")
		if !isLocal && strings.TrimSpace(s.APIKey) == "" {
			return i18n.T("远程服务商需要填写 API Key（本地模型请选择 ollama 或填写 localhost 地址）")
		}
	}
	if _, ok := config.ParseContextLength(s.ContextInput); !ok {
		return i18n.T("上下文长度格式无效（示例：32k / 64k / 128k / 200k / 1M）")
	}
	return ""
}

// BuildConfig overlays the wizard inputs onto baseCfg.
func (s *SetupState) BuildConfig(baseCfg config.Config) config.Config {
	next := baseCfg
	next.Provider = s.ProviderName()
	next.BaseURL = strings.TrimSpace(s.BaseURL)
	next.Model = strings.TrimSpace(s.Model)
	if next.Model == "" {
		if pr, ok := config.Presets[next.Provider]; ok {
			next.Model = pr.Model
		}
	}
	if strings.TrimSpace(s.APIKey) != "" {
		next.APIKey = strings.TrimSpace(s.APIKey)
	} else if s.APIKeyTouched {
		next.APIKey = ""
	}
	if n, ok := config.ParseContextLength(s.ContextInput); ok {
		next.ContextLength = n
	}
	next.ThinkingEffort = s.ThinkingEffort()
	return next
}

func maskSecret(k string) string {
	k = strings.TrimSpace(k)
	if k == "" {
		return ""
	}
	rs := []rune(k)
	if len(rs) <= 4 {
		return strings.Repeat("•", len(rs))
	}
	if len(rs) <= 8 {
		return strings.Repeat("•", len(rs)-2) + string(rs[len(rs)-2:])
	}
	prefix := string(rs[:3])
	suffix := string(rs[len(rs)-4:])
	return prefix + "••••••••" + suffix
}

func thinkingDesc(level config.ThinkingEffort) string {
	switch level {
	case config.ThinkingOff:
		return i18n.T("关闭（最快直接输出）")
	case config.ThinkingLow:
		return i18n.T("轻度（快速精炼推理）")
	case config.ThinkingHigh:
		return i18n.T("深度（复杂架构与边界严谨推演）")
	default:
		return i18n.T("均衡（推荐日常编程）")
	}
}

func renderSetupModal(s *SetupState, w int) []string {
	cardW := min(max(20, w-2), 84)
	innerW := max(16, cardW-4)
	border := "\x1b[38;2;79;146;255m"
	dim := "\x1b[90m"
	reset := "\x1b[0m"

	title := i18n.T(" Forge 环境配置向导 ")
	if s.IsOnboarding {
		title = i18n.T(" 欢迎使用 Forge · 首次环境配置引导 ")
	}
	topFill := max(2, cardW-2-DisplayWidth(title))
	var out []string
	out = append(out, border+"╭─\x1b[1;38;2;255;162;54m"+title+reset+border+strings.Repeat("─", topFill-1)+"╮"+reset)

	row := func(idx int, label, value, hint string) string {
		marker := "  "
		lblStyle := "\x1b[38;2;165;173;188m"
		valStyle := "\x1b[37m"
		if s.Focus == idx {
			marker = "\x1b[38;2;255;162;54m▸ \x1b[0m"
			lblStyle = "\x1b[1;38;2;92;156;255m"
			valStyle = "\x1b[1;37m"
		}
		line := fmt.Sprintf("%s%s%s%s %s%s%s", marker, lblStyle, PadRight(label, 12), reset, valStyle, value, reset)
		if hint != "" {
			line += "  " + dim + hint + reset
		}
		vis := TruncateVisual(line, innerW)
		pad := max(0, innerW-DisplayWidth(StripANSI(vis)))
		return border + "│ " + reset + vis + strings.Repeat(" ", pad) + border + " │" + reset
	}

	// Provider selector
	provVal := fmt.Sprintf("◀ %s ▶", s.ProviderName())
	provHint := i18n.T("←/→ 切换服务商")
	if s.ProviderName() == "demo" {
		provHint = i18n.T("离线演示模式，无需 API Key")
	}
	out = append(out, row(setupFieldProvider, i18n.T("服务商"), provVal, provHint))

	renderWithCursor := func(val string) string {
		rs := []rune(val)
		c := s.Cursor
		if c < 0 {
			c = 0
		}
		if c > len(rs) {
			c = len(rs)
		}
		return string(rs[:c]) + "\x1b[36m▏\x1b[0m" + string(rs[c:])
	}

	// Base URL
	urlDisp := s.BaseURL
	if urlDisp == "" {
		urlDisp = dim + i18n.T("(留空使用默认地址)") + reset
	} else if s.Focus == setupFieldBaseURL {
		urlDisp = renderWithCursor(urlDisp)
	}
	out = append(out, row(setupFieldBaseURL, i18n.T("接口地址"), urlDisp, i18n.T("支持中转/本地兼容接口")))

	// API Key
	keyDisp := maskSecret(s.APIKey)
	if keyDisp == "" {
		if s.ProviderName() == "demo" || s.ProviderName() == "ollama" {
			keyDisp = dim + i18n.T("(当前服务商无需密钥)") + reset
		} else {
			keyDisp = dim + i18n.T("(直接输入或 Ctrl+V 粘贴 API Key)") + reset
		}
	} else if s.Focus == setupFieldAPIKey {
		keyDisp += "\x1b[36m▏\x1b[0m"
	}
	keyHint := ""
	if pr, ok := config.Presets[s.ProviderName()]; ok && pr.KeyEnv != "" {
		keyHint = "env: " + pr.KeyEnv
	}
	out = append(out, row(setupFieldAPIKey, "API Key", keyDisp, keyHint))

	// Model
	modelDisp := s.Model
	if modelDisp == "" {
		modelDisp = dim + i18n.T("(输入模型名)") + reset
	} else if s.Focus == setupFieldModel {
		modelDisp = renderWithCursor(modelDisp)
	}
	out = append(out, row(setupFieldModel, i18n.T("模型名称"), modelDisp, i18n.T("可自定义任意模型 ID")))

	// Context Length
	ctxVal := fmt.Sprintf("◀ %s ▶", s.ContextInput)
	if s.Focus == setupFieldContext {
		ctxVal = fmt.Sprintf("◀ %s\x1b[36m▏\x1b[0m ▶", s.ContextInput)
	}
	out = append(out, row(setupFieldContext, i18n.T("上下文长度"), ctxVal, i18n.T("←/→ 32k..1M 或直接输入")))

	// Thinking Effort
	thinkVal := fmt.Sprintf("◀ %s ▶", s.ThinkingEffort())
	out = append(out, row(setupFieldThinking, i18n.T("思考强度"), thinkVal, thinkingDesc(s.ThinkingEffort())))

	// Save credential toggle
	check := "[ ]"
	saveText := i18n.T("仅本次会话使用 API Key（不落盘）")
	if s.SaveCredential {
		check = "\x1b[32m[✓]\x1b[0m"
		saveText = i18n.T("安全保存到 ~/.forge/credentials.json (0600)")
	}
	out = append(out, row(setupFieldSaveKey, i18n.T("凭据存储"), check+" "+saveText, i18n.T("Space 切换")))

	// Connection test button
	testBtn := i18n.T("[ 测试连接 ]")
	if s.Focus == setupFieldTest {
		testBtn = i18n.T("\x1b[48;2;255;162;54;30;1m  ⚡ 测试连接 (Enter)  \x1b[0m")
	}
	testHint := i18n.T("保存前验证 API Key 与地址")
	if s.Testing {
		testHint = "\x1b[33m" + i18n.T("正在测试连接…") + reset
	} else if s.TestMsg != "" {
		if s.TestOK {
			testHint = "\x1b[32m✓ " + s.TestMsg + reset
		} else {
			testHint = "\x1b[31m✗ " + s.TestMsg + reset
		}
	}
	out = append(out, row(setupFieldTest, i18n.T("连通测试"), testBtn, testHint))

	// Action button
	btn := i18n.T("[ 保存并立即生效 ]")
	if s.Focus == setupFieldConfirm {
		btn = i18n.T("\x1b[48;2;79;146;255;30;1m  ✓ 保存并立即生效 (Enter)  \x1b[0m")
	}
	out = append(out, row(setupFieldConfirm, i18n.T("完成配置"), btn, i18n.T("Esc 跳过/取消")))

	if s.ErrMsg != "" {
		errLine := "\x1b[31m✗ " + s.ErrMsg + reset
		vis := TruncateVisual(errLine, innerW)
		pad := max(0, innerW-DisplayWidth(StripANSI(vis)))
		out = append(out, border+"│ "+reset+vis+strings.Repeat(" ", pad)+border+" │"+reset)
	}

	footerHint := i18n.T(" ↑/↓ 移动 · ←/→ 切换选项 · Ctrl+U 清空当前项 · Enter 下一项/保存 · Esc 取消 ")
	botFill := max(2, cardW-2-DisplayWidth(footerHint))
	if botFill <= 2 {
		out = append(out, border+"╰"+strings.Repeat("─", cardW-2)+"╯"+reset)
	} else {
		out = append(out, border+"╰─"+dim+footerHint+reset+border+strings.Repeat("─", botFill-1)+"╯"+reset)
	}
	return out
}
