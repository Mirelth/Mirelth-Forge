package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

type RuleScope string

const (
	ScopeSession RuleScope = "session"
	ScopeGlobal  RuleScope = "global"
	ScopeProject RuleScope = "project"
)

type RuleEffect string

const (
	EffectAllow RuleEffect = "allow"
	EffectAsk   RuleEffect = "ask"
	EffectDeny  RuleEffect = "deny"
)

type Decision int

const (
	DecisionAllow Decision = iota
	DecisionAsk
	DecisionDeny
)

type ApprovalRule struct {
	Tool    string     `json:"tool"`
	Pattern string     `json:"pattern"`
	Label   string     `json:"label"`
	Scope   RuleScope  `json:"scope,omitempty"`
	Effect  RuleEffect `json:"effect,omitempty"`
}

var subcommandTools = map[string]bool{
	"git": true, "npm": true, "pnpm": true, "yarn": true, "docker": true,
	"kubectl": true, "cargo": true, "pip": true, "pip3": true, "brew": true,
	"apt": true, "systemctl": true, "go": true,
	"python": true, "python3": true, "node": true, "ruby": true, "perl": true, "php": true,
	"sh": true, "bash": true, "zsh": true, "pwsh": true, "powershell": true, "cmd": true, "cmd.exe": true,
	"env": true, "xargs": true, "curl": true, "wget": true, "ssh": true, "scp": true, "rsync": true,
	"chmod": true, "chown": true, "rm": true, "mv": true, "dd": true, "sudo": true, "su": true,
}

var writeTools = map[string]bool{
	"write_file": true, "edit_file": true, "apply_patch": true,
	"multi_edit": true, "lsp_rename": true, "lsp_code_action": true,
}

func normalizeSpaces(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func globToRegExp(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteByte('^')
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				out.WriteString(".*")
				i++
			} else {
				out.WriteString(`[^/]*`)
			}
		case '?':
			out.WriteString(`[^/]`)
		default:
			if strings.ContainsRune(`.+^${}()|[]\`, rune(c)) {
				out.WriteByte('\\')
			}
			out.WriteByte(c)
		}
	}
	out.WriteByte('$')
	return regexp.Compile(out.String())
}

func GlobMatch(pattern, value string) bool {
	re, err := globToRegExp(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(value)
}

func bashPattern(subject string) string {
	posix := AnalyzeCommand(subject, "linux")
	cmd := AnalyzeCommand(subject, "windows")
	if posix.HasOperators || cmd.HasOperators || len(posix.Tokens) == 0 {
		return ""
	}
	head := posix.Tokens[0]
	if len(posix.Tokens) > 1 && !strings.HasPrefix(posix.Tokens[1], "-") {
		return head + " " + posix.Tokens[1] + "*"
	}
	if subcommandTools[head] {
		return subject
	}
	return head + "*"
}

func writeSubject(args map[string]any) string {
	raw, _ := args["path"].(string)
	unified := strings.ReplaceAll(raw, `\`, "/")
	norm := path.Clean(unified)
	norm = strings.TrimPrefix(norm, "./")
	norm = strings.TrimRight(norm, "/")
	if norm == "." {
		return ""
	}
	return norm
}

func outsideWorkspace(subject string) bool {
	if subject == ".." || strings.HasPrefix(subject, "../") || strings.HasPrefix(subject, "/") {
		return true
	}
	if len(subject) >= 2 && ((subject[0] >= 'A' && subject[0] <= 'Z') || (subject[0] >= 'a' && subject[0] <= 'z')) && subject[1] == ':' {
		return true
	}
	return strings.HasPrefix(subject, "//")
}

func RuleFor(name string, args map[string]any) *ApprovalRule {
	switch {
	case name == "bash":
		cmd, _ := args["command"].(string)
		pat := bashPattern(normalizeSpaces(cmd))
		if pat == "" {
			return nil
		}
		return &ApprovalRule{Tool: "bash", Pattern: pat, Label: "bash:" + pat, Scope: ScopeSession}
	case name == "apply_patch", name == "spawn_agent":
		return nil
	case writeTools[name]:
		sub := writeSubject(args)
		if sub == "" || outsideWorkspace(sub) {
			return nil
		}
		dir := path.Dir(sub)
		pat := sub
		if dir != "." && dir != "" {
			pat = dir + "/**"
		}
		return &ApprovalRule{Tool: "write", Pattern: pat, Label: "write:" + pat, Scope: ScopeSession}
	case strings.HasPrefix(name, "mcp__"):
		return &ApprovalRule{Tool: "mcp", Pattern: name, Label: "mcp:" + name, Scope: ScopeSession}
	case strings.HasPrefix(name, "computer_"):
		return &ApprovalRule{Tool: "computer", Pattern: "*", Label: "computer:*", Scope: ScopeSession}
	default:
		return &ApprovalRule{Tool: name, Pattern: "*", Label: name + ":*", Scope: ScopeSession}
	}
}

func ParseRule(text string) (*ApprovalRule, error) {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil, fmt.Errorf("规则不能为空")
	}
	effect := EffectAllow
	low := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(low, "deny:"):
		effect = EffectDeny
		raw = strings.TrimSpace(raw[5:])
	case strings.HasPrefix(low, "ask:"):
		effect = EffectAsk
		raw = strings.TrimSpace(raw[4:])
	case strings.HasPrefix(low, "allow:"):
		effect = EffectAllow
		raw = strings.TrimSpace(raw[6:])
	}
	if raw == "" {
		return nil, fmt.Errorf("规则不能为空")
	}
	idx := strings.IndexByte(raw, ':')
	if idx <= 0 {
		pat := bashPattern(normalizeSpaces(raw))
		if pat == "" {
			return nil, fmt.Errorf("复合命令不能记为授权规则")
		}
		return &ApprovalRule{Tool: "bash", Pattern: pat, Label: "bash:" + pat, Effect: effect}, nil
	}
	tool := strings.TrimSpace(raw[:idx])
	pat := strings.TrimSpace(raw[idx+1:])
	if pat == "" {
		return nil, fmt.Errorf("规则模式不能为空")
	}
	if tool == "bash" {
		if AnalyzeCommand(pat, "linux").HasOperators || AnalyzeCommand(pat, "windows").HasOperators {
			return nil, fmt.Errorf("bash 规则不能包含 shell 操作符")
		}
	}
	return &ApprovalRule{Tool: tool, Pattern: pat, Label: tool + ":" + pat, Effect: effect}, nil
}

func ruleToolMatches(ruleTool, name string) bool {
	if ruleTool == name {
		return true
	}
	if ruleTool == "write" {
		return writeTools[name]
	}
	if ruleTool == "mcp" {
		return strings.HasPrefix(name, "mcp__")
	}
	if ruleTool == "computer" {
		return strings.HasPrefix(name, "computer_")
	}
	if ruleTool == "computer_action" {
		return strings.HasPrefix(name, "computer_") &&
			name != "computer_displays" && name != "computer_windows"
	}
	return false
}

func subjectFor(name string, args map[string]any) string {
	if name == "bash" {
		cmd, _ := args["command"].(string)
		return normalizeSpaces(cmd)
	}
	if writeTools[name] {
		return writeSubject(args)
	}
	if name == "web_fetch" {
		raw, _ := args["url"].(string)
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	return name
}

// Policy manages session and persisted approval rules. Managed rules and the
// approval floor come from the immutable system policy and cannot be removed
// through Remember/Forget or SetMode.
type Policy struct {
	mu            sync.RWMutex
	mode          config.ApprovalMode
	approvalFloor config.ApprovalMode
	rules         []ApprovalRule
	managed       []ApprovalRule
}

// NewPolicy creates a policy already clamped by the installed system policy so
// call sites that only pass cfg.Approval cannot bypass an enterprise floor.
func NewPolicy(mode config.ApprovalMode) *Policy {
	p := &Policy{mode: mode}
	p.ApplyManaged(config.LoadManagedPolicy())
	return p
}

func (p *Policy) Mode() config.ApprovalMode {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.mode
}

func (p *Policy) SetMode(mode config.ApprovalMode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = p.clampModeLocked(mode)
}

// IrreversibleAction reports whether a tool call is an irreversible high-risk
// action (destructive filesystem/DB/infra changes, force pushes, releases or
// external write APIs). This is an independent stop layer: it is evaluated
// before approval modes and allow rules so auto/--yes sessions still require
// explicit confirmation.
func IrreversibleAction(name string, args map[string]any) (bool, string) {
	if name != "bash" {
		low := strings.ToLower(strings.TrimSpace(name))
		if strings.HasPrefix(low, "mcp__") {
			for _, kw := range []string{"delete", "destroy", "drop", "terminate", "purge", "revoke"} {
				if strings.Contains(low, kw) {
					return true, "mcp:" + kw
				}
			}
		}
		return false, ""
	}
	cmd, _ := args["command"].(string)
	norm := strings.ToLower(normalizeSpaces(cmd))
	if norm == "" {
		return false, ""
	}
	if (strings.HasPrefix(norm, "echo ") || strings.HasPrefix(norm, "printf ")) &&
		!strings.ContainsAny(norm, ";&|`\n\r") && !strings.Contains(norm, "$(") {
		return false, ""
	}
	// Also evaluate a de-quoted view so destructive commands hidden inside
	// quoted shell payloads ("sh -c 'rm -rf /'", $(rm -rf ...)) or interpreter
	// one-liners (python -c "shutil.rmtree(...)") are still caught. The raw
	// view is kept so quoting-sensitive patterns keep working.
	dequoted := strings.ToLower(normalizeSpaces(stripShellQuotes(cmd)))
	candidates := []string{norm}
	if dequoted != norm {
		candidates = append(candidates, dequoted)
	}
	rules := []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(^|[;&|()\s])(rm\s+(-[a-z]*[rf][a-z]*\s+)+|rm\s+(-[a-z]*\s+)*--(recursive|force))|(^|[;&|()\s])rm\s+(-[a-z]*\s+)*--recursive`), "rm-recursive"},
		{regexp.MustCompile(`\bgit\s+push\b[^;&|]*(--force\b|--force-with-lease\b|\s-f(\s|$)|\s\+[a-z0-9._/-]+)`), "git-force-push"},
		{regexp.MustCompile(`\bgit\s+reset\s+--hard\b`), "git-reset-hard"},
		{regexp.MustCompile(`\bgit\s+clean\s+(-[a-z]*f[a-z]*|-f)`), "git-clean"},
		{regexp.MustCompile(`\b(drop\s+(table|database|schema|index)|truncate\s+table)\b`), "sql-drop"},
		{regexp.MustCompile(`\bkubectl\s+delete\b`), "kubectl-delete"},
		{regexp.MustCompile(`\bhelm\s+(uninstall|delete)\b`), "helm-delete"},
		{regexp.MustCompile(`\bterraform\s+(destroy|apply\s+-auto-approve)\b`), "terraform-destroy"},
		{regexp.MustCompile(`\b(npm|pnpm|yarn|cargo|pip|poetry|gem|twine|gh)\s+(publish|release\s+create|release\s+delete)\b`), "release-publish"},
		{regexp.MustCompile(`\bdocker\s+push\b`), "docker-push"},
		{regexp.MustCompile(`\b(curl|wget)\b[^;&|]*\s(-x\s+(post|put|patch|delete)\b|--request\s+(post|put|patch|delete)\b|(-d|--data|--data-raw|--data-binary|-t|--upload-file)\b)`), "external-write-api"},
		{regexp.MustCompile(`\b(curl|wget)\b[^;&|]*\s(-F|--form|--form-string|--post-data|--post-file)\b`), "external-write-api"},
		{regexp.MustCompile(`\bfind\b[^;&|]*\s-delete\b`), "find-delete"},
		{regexp.MustCompile(`\b(shred|wipefs)\b|\bmkfs(\.[a-z0-9]+)?\b`), "disk-destroy"},
		{regexp.MustCompile(`\bdd\b[^;&|]*\bof=/dev/`), "raw-disk-write"},
		{regexp.MustCompile(`(?i)\bremove-item\b[^;&|]*-recurse\b|\b(rmdir|rd)\b[^;&|]*/s\b|\bdel\b[^;&|]*/f\b[^;&|]*/s\b|\bdel\b[^;&|]*/s\b[^;&|]*/f\b`), "windows-rm-recursive"},
		{regexp.MustCompile(`(?i)\b(python[0-9.]*|node|perl|ruby|php)\b[^\n]*\b(shutil\.rmtree|os\.(remove|unlink|rmdir|removedirs)|fs\s*\)?\s*\.\s*(rm|rmSync|rmdir|rmdirSync|unlink|unlinkSync)|file\.delete|fileutils\.rm_rf|unlink\s*\()`), "interpreter-delete"},
	}
	for _, candidate := range candidates {
		for _, r := range rules {
			if r.re.MatchString(candidate) {
				return true, r.reason
			}
		}
	}
	return false, ""
}

// stripShellQuotes removes shell quote characters (single, double, backtick,
// backslash) so destructive payloads wrapped in quotes are visible to the
// irreversible-action rules. Whitespace inside the original quoting does not
// change the tokenization meaningfully for these patterns.
func stripShellQuotes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`', '\\':
			// Drop quote characters so quoted payloads keep their exact token
			// boundaries: sh -c 'rm -rf /' -> sh -c rm -rf /.
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func (r ApprovalRule) effectiveEffect() RuleEffect {
	if r.Effect == EffectDeny || r.Effect == EffectAsk {
		return r.Effect
	}
	return EffectAllow
}

// patchTargetPaths extracts every unique target path referenced by unified
// diff headers (+++ / ---) so apply_patch cannot bypass path-specific deny/ask
// rules via args["patch"] when args["path"] is absent.
func patchTargetPaths(patch string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string, stripAB bool) {
		if idx := strings.IndexByte(raw, '\t'); idx >= 0 {
			raw = raw[:idx]
		}
		p := strings.TrimSpace(raw)
		if stripAB {
			// Unified diff headers carry a/ and b/ prefixes; Codex "*** File:"
			// headers carry the literal repo path and must not be trimmed.
			p = strings.TrimPrefix(p, "a/")
			p = strings.TrimPrefix(p, "b/")
		}
		if p == "" || p == "/dev/null" {
			return
		}
		p = strings.ReplaceAll(p, "\\", "/")
		p = strings.TrimPrefix(p, "./")
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "):
			add(strings.TrimPrefix(line, "+++ "), true)
		case strings.HasPrefix(line, "--- "):
			add(strings.TrimPrefix(line, "--- "), true)
		// Codex-style patch headers used by apply_patch's own parser
		// (internal/tools/fs_edit.go): "*** Update File:", "*** Add File:",
		// "*** Delete File:".
		case strings.HasPrefix(line, "*** Update File:"):
			add(strings.TrimPrefix(line, "*** Update File:"), false)
		case strings.HasPrefix(line, "*** Add File:"):
			add(strings.TrimPrefix(line, "*** Add File:"), false)
		case strings.HasPrefix(line, "*** Delete File:"):
			add(strings.TrimPrefix(line, "*** Delete File:"), false)
		}
	}
	return out
}

// Evaluate applies 3-state rules with precedence Deny > Ask > Allow before mode defaults.
func (p *Policy) Evaluate(name string, args map[string]any, readOnly bool) (Decision, *ApprovalRule) {
	if name == "apply_patch" {
		if patch, _ := args["patch"].(string); strings.TrimSpace(patch) != "" {
			if paths := patchTargetPaths(patch); len(paths) > 0 {
				var askDec Decision
				var askRule *ApprovalRule
				for _, target := range paths {
					subArgs := map[string]any{"path": target}
					dec, rule := p.evaluateSubject(name, subArgs, target, readOnly)
					if dec == DecisionDeny {
						return dec, rule
					}
					if dec == DecisionAsk && askRule == nil {
						askDec, askRule = dec, rule
					}
				}
				if askDec == DecisionAsk {
					return DecisionAsk, askRule
				}
				return DecisionAllow, nil
			}
		}
	}
	return p.evaluateSubject(name, args, subjectFor(name, args), readOnly)
}

func (p *Policy) evaluateSubject(name string, args map[string]any, sub string, readOnly bool) (Decision, *ApprovalRule) {
	hasShellOps := name == "bash" && (AnalyzeCommand(sub, "linux").HasOperators || AnalyzeCommand(sub, "windows").HasOperators)
	outside := writeTools[name] && outsideWorkspace(sub)

	p.mu.RLock()
	mode := p.clampModeLocked(p.mode)
	managed := append([]ApprovalRule(nil), p.managed...)
	rules := append([]ApprovalRule(nil), p.rules...)
	p.mu.RUnlock()

	var askHit *ApprovalRule
	var allowHit *ApprovalRule
	scan := func(list []ApprovalRule) *ApprovalRule {
		for i := range list {
			r := list[i]
			if !ruleToolMatches(r.toolOrLabel(), name) || !GlobMatch(r.Pattern, sub) {
				continue
			}
			switch r.effectiveEffect() {
			case EffectDeny:
				cp := r
				return &cp
			case EffectAsk:
				if askHit == nil {
					cp := r
					askHit = &cp
				}
			case EffectAllow:
				if !hasShellOps && !outside && allowHit == nil {
					cp := r
					allowHit = &cp
				}
			}
		}
		return nil
	}
	// Managed rules are evaluated first; deny/ask always win over later rules.
	if deny := scan(managed); deny != nil {
		return DecisionDeny, deny
	}
	if deny := scan(rules); deny != nil {
		return DecisionDeny, deny
	}
	// Independent irreversible-action stop layer: runs before ask/allow rules
	// and before the ApprovalNever (auto/--yes) shortcut. Deny rules above still
	// win; nothing else can turn an irreversible action into an allow.
	if irreversible, reason := IrreversibleAction(name, args); irreversible {
		return DecisionAsk, &ApprovalRule{
			Tool: name, Pattern: sub, Label: "irreversible:" + reason,
			Effect: EffectAsk, Scope: ScopeSession,
		}
	}
	if askHit != nil {
		return DecisionAsk, askHit
	}
	if mode == config.ApprovalNever {
		return DecisionAllow, nil
	}
	if mode == config.ApprovalAll {
		return DecisionAsk, nil
	}
	if readOnly {
		return DecisionAllow, nil
	}
	if allowHit != nil {
		return DecisionAllow, allowHit
	}
	return DecisionAsk, nil
}

func (p *Policy) Needs(name string, args map[string]any, readOnly bool) bool {
	dec, _ := p.Evaluate(name, args, readOnly)
	return dec != DecisionAllow
}

func (p *Policy) Matches(name string, args map[string]any) bool {
	sub := subjectFor(name, args)
	if name == "bash" && (AnalyzeCommand(sub, "linux").HasOperators || AnalyzeCommand(sub, "windows").HasOperators) {
		return false
	}
	if writeTools[name] && outsideWorkspace(sub) {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, list := range [][]ApprovalRule{p.managed, p.rules} {
		for _, r := range list {
			if r.effectiveEffect() == EffectAllow && ruleToolMatches(r.toolOrLabel(), name) && GlobMatch(r.Pattern, sub) {
				return true
			}
		}
	}
	return false
}

func (r ApprovalRule) toolOrLabel() string {
	return r.Tool
}

func (p *Policy) Remember(rule ApprovalRule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, existing := range p.rules {
		if existing.Label == rule.Label && existing.effectiveEffect() == rule.effectiveEffect() {
			p.rules[i] = rule
			return
		}
	}
	p.rules = append(p.rules, rule)
}

func (p *Policy) Forget(label string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, r := range p.rules {
		if r.Label == label {
			p.rules = append(p.rules[:i], p.rules[i+1:]...)
			return true
		}
	}
	return false
}

func (p *Policy) List() []ApprovalRule {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]ApprovalRule, len(p.rules))
	copy(out, p.rules)
	return out
}

// ---- Persistent permissions (global + hash-trusted project) ----

type permFile struct {
	Rules []ApprovalRule `json:"rules"`
}

func globalPermPath(dataDir string) string {
	return filepath.Join(dataDir, "permissions.json")
}

func projectPermPath(cwd string) string {
	return filepath.Join(cwd, ".forge", "permissions.json")
}

func trustPermPath(dataDir string) string {
	return filepath.Join(dataDir, "trusted-permissions.json")
}

func projectPermHash(cwd string) (string, bool) {
	raw, err := os.ReadFile(projectPermPath(cwd))
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), true
}

func trustKey(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

func ProjectPermissionsTrusted(cfg config.Config) bool {
	hash, exists := projectPermHash(cfg.Cwd)
	if !exists {
		return true
	}
	raw, err := os.ReadFile(trustPermPath(cfg.DataDir))
	if err != nil {
		return false
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	return m[trustKey(projectPermPath(cfg.Cwd))] == hash
}

func TrustProjectPermissions(cfg config.Config) bool {
	hash, exists := projectPermHash(cfg.Cwd)
	if !exists {
		return false
	}
	m := map[string]string{}
	if raw, err := os.ReadFile(trustPermPath(cfg.DataDir)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	m[trustKey(projectPermPath(cfg.Cwd))] = hash
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return false
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false
	}
	return os.WriteFile(trustPermPath(cfg.DataDir), append(data, '\n'), 0o600) == nil
}

func readPermFile(file string, scope RuleScope) []ApprovalRule {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var pf permFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		return nil
	}
	var valid []ApprovalRule
	for _, r := range pf.Rules {
		if r.Tool == "" || r.Pattern == "" {
			continue
		}
		if r.Tool == "bash" && (AnalyzeCommand(r.Pattern, "linux").HasOperators || AnalyzeCommand(r.Pattern, "windows").HasOperators) {
			continue
		}
		r.Label = r.Tool + ":" + r.Pattern
		r.Scope = scope
		r.Effect = r.effectiveEffect()
		valid = append(valid, r)
	}
	return valid
}

func (p *Policy) LoadPersistent(cfg config.Config) (skippedProject bool) {
	for _, r := range readPermFile(globalPermPath(cfg.DataDir), ScopeGlobal) {
		p.Remember(r)
	}
	if _, exists := projectPermHash(cfg.Cwd); exists {
		if !ProjectPermissionsTrusted(cfg) {
			return true
		}
		for _, r := range readPermFile(projectPermPath(cfg.Cwd), ScopeProject) {
			p.Remember(r)
		}
	}
	return false
}

func SavePersistentRule(cfg config.Config, scope RuleScope, rule ApprovalRule) error {
	if scope != ScopeGlobal && scope != ScopeProject {
		return fmt.Errorf("无效持久化作用域：%s", scope)
	}
	if rule.Tool == "" || rule.Pattern == "" {
		return fmt.Errorf("空规则不可持久化")
	}
	if rule.Tool == "bash" && (AnalyzeCommand(rule.Pattern, "linux").HasOperators || AnalyzeCommand(rule.Pattern, "windows").HasOperators) {
		return fmt.Errorf("含操作符的 bash 规则不可持久化")
	}
	rule.Label = rule.Tool + ":" + rule.Pattern
	rule.Scope = scope
	rule.Effect = rule.effectiveEffect()

	target := globalPermPath(cfg.DataDir)
	if scope == ScopeProject {
		target = projectPermPath(cfg.Cwd)
	}
	existing := readPermFile(target, scope)
	updated := false
	for i, r := range existing {
		if r.Label == rule.Label && r.effectiveEffect() == rule.Effect {
			existing[i] = rule
			updated = true
			break
		}
	}
	if !updated {
		existing = append(existing, rule)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(permFile{Rules: existing}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(target, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if scope == ScopeProject {
		TrustProjectPermissions(cfg)
	}
	return nil
}
