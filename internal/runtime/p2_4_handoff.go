package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// P2-4 single-turn overflow handoff limits and framing tags. Each summary
// section has its own byte cap so all four required sections always survive the
// 8 KiB whole-summary budget.
const (
	maxTurnHandoffs           = 2
	contextRedlinePercent     = 90
	handoffSummaryMaxBytes    = 8000
	handoffGoalMaxBytes       = 900
	handoffFilesMaxBytes      = 1500
	handoffStepsMaxBytes      = 1500
	handoffFactMaxBytes       = 320
	handoffNarrationMaxBytes  = 220
	handoffSummarySafetyBytes = 64
	handoffSummaryMinFacts    = 160
)

const (
	handoffSummaryTag           = "<turn-checkpoint-handoff>"
	handoffSummaryCloseTag      = "</turn-checkpoint-handoff>"
	handoffContinuationTag      = "<turn-handoff-continuation>"
	handoffContinuationCloseTag = "</turn-handoff-continuation>"
)

// errContextRedline is returned by handoffRedlineProvider before a model request
// would exceed the context window redline. It carries the context_length_exceeded
// marker so the existing overflow classifier treats it like a provider 413.
var errContextRedline = errors.New("context_length_exceeded: context window redline reached (>=90%)")

// turnToolObservation captures one tool call and its result inside a single
// RunTurn so a lossless handoff can list modified files and confirmed facts
// after Synth's in-memory tool history is discarded.
type turnToolObservation struct {
	ID        string
	Name      string
	Args      string
	Result    string
	IsError   bool
	Completed bool
}

// turnHandoffState is carried through the turn context. Handoff budgets,
// per-attempt tool-call count (for the 90% redline guard), and observed tool
// activity live here instead of on Engine so concurrent/nested turns stay
// isolated.
type turnHandoffState struct {
	mu           sync.Mutex
	observations []turnToolObservation
	currentCalls int
	handoffs     int
	narration    string
}

func newTurnHandoffState() *turnHandoffState {
	return &turnHandoffState{}
}

type turnHandoffKey struct{}

func withTurnHandoffState(ctx context.Context, st *turnHandoffState) context.Context {
	if st == nil {
		return ctx
	}
	return context.WithValue(ctx, turnHandoffKey{}, st)
}

func turnHandoffStateFromContext(ctx context.Context) *turnHandoffState {
	if ctx == nil {
		return nil
	}
	st, _ := ctx.Value(turnHandoffKey{}).(*turnHandoffState)
	return st
}

func (s *turnHandoffState) observeToolCall(ev synth.StreamEvent) {
	if s == nil {
		return
	}
	id, name, args := "", ev.Content, ""
	switch tc := ev.Data.(type) {
	case *synth.ToolCall:
		if tc != nil {
			id, name, args = tc.ID, tc.Name, tc.Args
		}
	case synth.ToolCall:
		id, name, args = tc.ID, tc.Name, tc.Args
	}
	s.mu.Lock()
	s.currentCalls++
	s.observations = append(s.observations, turnToolObservation{ID: id, Name: name, Args: args})
	s.mu.Unlock()
}

func (s *turnHandoffState) observeToolResult(ev synth.StreamEvent) {
	if s == nil {
		return
	}
	isErr := streamEventToolIsError(ev.Data)
	s.mu.Lock()
	s.completeObservationLocked("", ev.Content, isErr)
	s.mu.Unlock()
}

// recordToolExecution records a tool call and its typed result directly from
// the native agent loop without inspecting unexported event payloads via reflect.
func (s *turnHandoffState) recordToolExecution(id, name, args, result string, isErr bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.currentCalls++
	s.observations = append(s.observations, turnToolObservation{
		ID:        id,
		Name:      name,
		Args:      args,
		Result:    result,
		IsError:   isErr,
		Completed: true,
	})
	s.mu.Unlock()
}

// streamEventToolIsError reads IsError from Synth's internal tool-result event
// payload; the concrete type is not exported by the synth package, so reflect.
func streamEventToolIsError(data any) bool {
	if data == nil {
		return false
	}
	v := reflect.ValueOf(data)
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return false
	}
	f := v.FieldByName("IsError")
	return f.IsValid() && f.Kind() == reflect.Bool && f.Bool()
}

func (s *turnHandoffState) completeObservationLocked(id, content string, isErr bool) {
	idx := -1
	if id != "" {
		for i := len(s.observations) - 1; i >= 0; i-- {
			o := s.observations[i]
			if !o.Completed && o.ID == id {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i := len(s.observations) - 1; i >= 0; i-- {
			o := s.observations[i]
			if !o.Completed && (o.ID == "" || id == "") {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		s.observations = append(s.observations, turnToolObservation{
			ID:        id,
			Result:    content,
			IsError:   isErr,
			Completed: true,
		})
		return
	}
	s.observations[idx].Result = content
	s.observations[idx].IsError = isErr
	s.observations[idx].Completed = true
}

func (s *turnHandoffState) currentAttemptCallCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentCalls
}

func (s *turnHandoffState) resetAttempt() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.currentCalls = 0
	s.mu.Unlock()
}

func (s *turnHandoffState) handoffsUsed() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handoffs
}

func (s *turnHandoffState) noteHandoff() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handoffs++
	s.currentCalls = 0
	return s.handoffs
}

func (s *turnHandoffState) noteNarration(content string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	if trunc, ok := textutil.TruncateRunes(oneLine(content, 400), 400); ok {
		content = trunc + "…"
	}
	s.mu.Lock()
	s.narration = content
	s.mu.Unlock()
}

func (s *turnHandoffState) snapshotObservations() ([]turnToolObservation, string) {
	if s == nil {
		return nil, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]turnToolObservation(nil), s.observations...), s.narration
}

// handoffRedlineProvider watches the request size right before the model call.
// Once tools have already executed in the current attempt, a request at or above
// 90% of the context window is rejected locally so RunTurn can hand off instead
// of waiting for a provider 413 mid-turn.
type handoffRedlineProvider struct {
	synth.Provider
	contextLength   int
	toolDefinitions func() []synth.ToolDefinition
}

func (p *handoffRedlineProvider) redline(ctx context.Context, messages []synth.ChatMessage) error {
	if p == nil || p.Provider == nil || p.contextLength <= 0 {
		return nil
	}
	st := turnHandoffStateFromContext(ctx)
	if st == nil {
		return nil
	}
	// A tool call has executed in this attempt if the tracker saw one or the
	// outgoing history already carries a tool-role result message (covers a fast
	// Synth loop outrunning the event consumer).
	if st.currentAttemptCallCount() <= 0 && !chatMessagesHaveToolRole(messages) {
		return nil
	}
	estimate := estimateChatTokens(messages)
	if p.toolDefinitions != nil {
		estimate += estimateToolDefinitionTokens(p.toolDefinitions())
	}
	if estimate*100 >= p.contextLength*contextRedlinePercent {
		return errContextRedline
	}
	return nil
}

func chatMessagesHaveToolRole(messages []synth.ChatMessage) bool {
	for _, m := range messages {
		if strings.EqualFold(strings.TrimSpace(m.Role), "tool") {
			return true
		}
	}
	return false
}

func (p *handoffRedlineProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	if req != nil {
		if err := p.redline(ctx, req.Messages); err != nil {
			ch := make(chan synth.Chunk, 1)
			ch <- synth.Chunk{Error: err.Error()}
			close(ch)
			return ch, nil
		}
	}
	return p.Provider.Stream(ctx, req)
}

func (p *handoffRedlineProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	if req != nil {
		if err := p.redline(ctx, req.Messages); err != nil {
			return nil, err
		}
	}
	return p.Provider.Complete(ctx, req)
}

func (p *handoffRedlineProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	if req != nil {
		if err := p.redline(ctx, req.Messages); err != nil {
			return nil, err
		}
	}
	return p.Provider.CallTools(ctx, req)
}

func estimateChatTokens(messages []synth.ChatMessage) int {
	total := 0
	for _, m := range messages {
		total += session.EstimateTokens(m.Content) + 8
		total += session.EstimateTokens(m.ToolCallID)
		for _, tc := range m.ToolCalls {
			total += session.EstimateTokens(tc.ID) + session.EstimateTokens(tc.Name) + session.EstimateTokens(tc.Arguments) + 8
		}
	}
	return total
}

// estimateToolDefinitionTokens accounts for the advertised tool schemas, which
// travel alongside messages (SetToolDefinitions / req.Tools) and count toward
// the provider's context window.
func estimateToolDefinitionTokens(defs []synth.ToolDefinition) int {
	total := 0
	for _, def := range defs {
		total += session.EstimateTokens(def.Type) + 16
		total += session.EstimateTokens(def.Function.Name) + session.EstimateTokens(def.Function.Description) + 8
		if len(def.Function.Parameters) > 0 {
			if raw, err := json.Marshal(def.Function.Parameters); err == nil {
				total += session.EstimateTokens(string(raw))
			} else {
				total += len(def.Function.Parameters) * 8
			}
		}
	}
	return total
}

func (e *Engine) handoffSessionGoal() string {
	if e != nil && e.Guard != nil {
		return strings.TrimSpace(e.Guard.Goal())
	}
	return ""
}

func (e *Engine) handoffTodos() []tools.TodoItem {
	if e != nil && e.Todos != nil {
		return e.Todos.List()
	}
	return nil
}

func handoffRemainingSteps(todos []tools.TodoItem) []string {
	var steps []string
	for _, it := range todos {
		content := strings.TrimSpace(it.Content)
		if content == "" || it.Status == "done" || it.Status == "completed" {
			continue
		}
		status := it.Status
		if status == "" {
			status = "pending"
		}
		steps = append(steps, fmt.Sprintf("- [%s] %s", status, oneLine(content, 200)))
	}
	if len(steps) == 0 {
		steps = []string{
			"- 继续完成原始目标，不要缩小范围或遗漏验收项。",
			"- 先核对「已修改文件清单」中文件的当前内容，补齐尚未完成的修改。",
			"- 运行与改动直接相关的验证命令确认通过，然后给出最终结论。",
		}
	}
	return steps
}

func handoffCanMutateWorkspace(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "write_file", "edit_file", "apply_patch", "create_file", "delete_file", "move_file", "rename_file",
		"bash", "run_code":
		return true
	}
	return false
}

func handoffCleanPatchPath(p string) string {
	p = strings.TrimSpace(p)
	if idx := strings.IndexByte(p, '\t'); idx >= 0 {
		p = strings.TrimSpace(p[:idx])
	}
	p = strings.Trim(p, `"`)
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		p = p[2:]
	}
	if p == "" || p == "/dev/null" {
		return ""
	}
	return p
}

func handoffPatchPaths(patch string) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		var p string
		switch {
		case strings.HasPrefix(line, "+++ "):
			p = strings.TrimPrefix(line, "+++ ")
		case strings.HasPrefix(line, "--- "):
			p = strings.TrimPrefix(line, "--- ")
		case strings.HasPrefix(line, "*** Update File:"):
			p = strings.TrimPrefix(line, "*** Update File:")
		case strings.HasPrefix(line, "*** Add File:"):
			p = strings.TrimPrefix(line, "*** Add File:")
		case strings.HasPrefix(line, "*** Delete File:"):
			p = strings.TrimPrefix(line, "*** Delete File:")
		default:
			continue
		}
		if p = handoffCleanPatchPath(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var (
	handoffRunCodeWriteDqRe  = regexp.MustCompile(`(?s)tools\.(write_file|edit_file)\s*\(\s*\{[^}]*?\b(path|file_path|filePath)\s*:\s*"([^"\n]+)"`)
	handoffRunCodeWriteSqRe  = regexp.MustCompile(`(?s)tools\.(write_file|edit_file)\s*\(\s*\{[^}]*?\b(path|file_path|filePath)\s*:\s*'([^'\n]+)'`)
	handoffRunCodeBashDqRe   = regexp.MustCompile(`(?s)tools\.bash\s*\(\s*\{[^}]*?\bcommand\s*:\s*"((\\.|[^"\\\n])*)"`)
	handoffRunCodeBashSqRe   = regexp.MustCompile(`(?s)tools\.bash\s*\(\s*\{[^}]*?\bcommand\s*:\s*'([^'\n]*)'`)
	handoffPythonOpenDqRe    = regexp.MustCompile(`(?s)\bopen\s*\(\s*"([^"\n]+)"\s*,\s*"[^"]*[wax+][^"]*"`)
	handoffPythonOpenSqRe    = regexp.MustCompile(`(?s)\bopen\s*\(\s*'([^'\n]+)'\s*,\s*'[^']*[wax+][^']*'`)
	handoffPythonOpenModeRe  = regexp.MustCompile(`(?s)\bopen\s*\(\s*["']([^"'\n]+)["']\s*,\s*mode\s*=\s*["'][^"']*[wax+][^"']*["']`)
	handoffPythonPathWriteRe = regexp.MustCompile(`(?s)\bPath\s*\(\s*["']([^"'\n]+)["']\s*\)\s*\.\s*write_(text|bytes)\s*\(`)
	handoffNodeWriteRe       = regexp.MustCompile(`(?s)\b(writeFileSync|writeFile|appendFileSync|appendFile|createWriteStream|unlinkSync|unlink)\s*\(\s*["']([^"'\n]+)["']`)
	handoffNodeTransferRe    = regexp.MustCompile(`(?s)\b(renameSync|rename|copyFileSync|copyFile)\s*\(\s*["'][^"'\n]+["']\s*,\s*["']([^"'\n]+)["']`)
)

func handoffUnescapeJS(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\t`, "\t")
	s = strings.ReplaceAll(s, `\"`, `"`)
	s = strings.ReplaceAll(s, `\'`, `'`)
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s
}

func handoffAppendMatches(dst []string, re *regexp.Regexp, src string, group int) []string {
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		if group < len(m) && strings.TrimSpace(m[group]) != "" {
			dst = append(dst, m[group])
		}
	}
	return dst
}

func handoffRunCodeModifiedTargets(lang, code string) []string {
	return handoffRunCodeModifiedTargetsIn("", lang, code)
}

func handoffRunCodeModifiedTargetsIn(cwd, lang, code string) []string {
	if strings.TrimSpace(code) == "" {
		return nil
	}
	var out []string
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "javascript", "js", "typescript", "ts", "node", "nodejs":
		out = handoffAppendMatches(out, handoffRunCodeWriteDqRe, code, 3)
		out = handoffAppendMatches(out, handoffRunCodeWriteSqRe, code, 3)
		out = handoffAppendMatches(out, handoffNodeWriteRe, code, 2)
		out = handoffAppendMatches(out, handoffNodeTransferRe, code, 2)
		for _, m := range handoffRunCodeBashDqRe.FindAllStringSubmatch(code, -1) {
			out = append(out, handoffBashModifiedTargetsIn(cwd, handoffUnescapeJS(m[1]))...)
		}
		for _, m := range handoffRunCodeBashSqRe.FindAllStringSubmatch(code, -1) {
			out = append(out, handoffBashModifiedTargetsIn(cwd, m[1])...)
		}
	case "python", "py", "python3":
		out = handoffAppendMatches(out, handoffPythonOpenDqRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonOpenSqRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonOpenModeRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonPathWriteRe, code, 1)
	case "bash", "sh", "shell":
		out = append(out, handoffBashModifiedTargetsIn(cwd, code)...)
	}
	return out
}

func handoffCleanShellPath(p string) string {
	p = strings.TrimSpace(strings.Trim(p, `"'`))
	if p == "" || p == "-" || p == "/dev/null" || p == "NUL" {
		return ""
	}
	if strings.HasPrefix(p, "&") || strings.HasPrefix(p, "$") || strings.HasPrefix(p, "#") || strings.HasPrefix(p, ">") || strings.HasPrefix(p, "<") {
		return ""
	}
	return p
}

// handoffBashRedirectionTargets scans unquoted shell redirection operators
// (> file, >> file, 2> file) without executing the command.
func handoffBashRedirectionTargets(cmd string) []string {
	var out []string
	var quote byte
	escaped := false
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch != '>' {
			continue
		}
		j := i + 1
		if j < len(cmd) && cmd[j] == '>' {
			j++
		}
		for j < len(cmd) && (cmd[j] == ' ' || cmd[j] == '\t') {
			j++
		}
		if j >= len(cmd) {
			break
		}
		if cmd[j] == '&' {
			// fd duplication such as >&1 / 2>&1: not a file target.
			i = j
			continue
		}
		start := j
		var tq byte
		for j < len(cmd) {
			c := cmd[j]
			if tq != 0 {
				if c == tq {
					tq = 0
				}
				j++
				continue
			}
			if c == '\'' || c == '"' {
				tq = c
				j++
				continue
			}
			if c == '\\' && j+1 < len(cmd) {
				j += 2
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' || c == '&' || c == '|' || c == '<' || c == '>' || c == '(' || c == ')' {
				break
			}
			j++
		}
		if p := handoffCleanShellPath(cmd[start:j]); p != "" {
			out = append(out, p)
		}
		i = j - 1
	}
	return out
}

func handoffShellSegments(cmd string) []string {
	var segs []string
	var b strings.Builder
	var quote byte
	escaped := false
	flush := func() {
		if strings.TrimSpace(b.String()) != "" {
			segs = append(segs, b.String())
		}
		b.Reset()
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			continue
		}
		if quote != 0 {
			b.WriteByte(ch)
			if ch == '\\' && quote == '"' {
				escaped = true
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			b.WriteByte(ch)
		case '\\':
			b.WriteByte(ch)
			escaped = true
		case '\n', '\r', ';', '|':
			flush()
		case '&':
			if i > 0 && (cmd[i-1] == '>' || cmd[i-1] == '<') {
				b.WriteByte(ch)
				continue
			}
			flush()
		default:
			b.WriteByte(ch)
		}
	}
	flush()
	return segs
}

func handoffShellTokens(seg string) []string {
	var toks []string
	var b strings.Builder
	var quote byte
	escaped, inTok := false, false
	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			inTok = true
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			b.WriteByte(ch)
			inTok = true
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			inTok = true
		case '\\':
			escaped = true
			inTok = true
		case ' ', '\t':
			if inTok {
				toks = append(toks, b.String())
				b.Reset()
				inTok = false
			}
		default:
			b.WriteByte(ch)
			inTok = true
		}
	}
	if inTok {
		toks = append(toks, b.String())
	}
	return toks
}

func handoffBaseCommand(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	tok = strings.ToLower(tok)
	return strings.TrimSuffix(tok, ".exe")
}

// handoffCommandArgs returns positional arguments while skipping options and
// the separate values consumed by options listed in valueOpts (for example
// `truncate -s 0 file` or `touch -d <date> file`).
func handoffCommandArgs(toks []string, valueOpts map[string]bool) []string {
	var out []string
	afterDash := false
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if afterDash {
			out = append(out, t)
			continue
		}
		if t == "--" {
			afterDash = true
			continue
		}
		if strings.HasPrefix(t, "-") && t != "-" {
			if valueOpts != nil && valueOpts[t] {
				i++
			}
			continue
		}
		out = append(out, t)
	}
	return out
}

func handoffHasShortFlag(args []string, flag byte) bool {
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "--") || !strings.HasPrefix(tok, "-") || len(tok) < 2 {
			continue
		}
		for i := 1; i < len(tok); i++ {
			if tok[i] == flag {
				return true
			}
		}
	}
	return false
}

func handoffPatchFilePaths(cwd, patchPath string) []string {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(patchPath) == "" || patchPath == "-" {
		return nil
	}
	abs, err := security.ResolveWithin(cwd, patchPath)
	if err != nil {
		return nil
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() > 256*1024 {
		return nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil
	}
	return handoffPatchPaths(string(data))
}

func handoffGitSubcommand(args []string) (string, []string, bool) {
	for i := 0; i < len(args); i++ {
		t := args[i]
		if t == "--" {
			continue
		}
		if strings.HasPrefix(t, "-") {
			switch t {
			case "-C", "-c", "--git-dir", "--work-tree", "--namespace":
				i++
			}
			continue
		}
		return t, args[i+1:], true
	}
	return "", nil, false
}

func handoffGitApplyTargets(cwd string, args []string) []string {
	for _, t := range args {
		switch t {
		case "--check", "--stat", "--numstat", "--summary", "--name-only", "--name-status", "--shortstat", "--verify":
			return nil
		}
	}
	valueOpts := map[string]bool{
		"-p": true, "--strip": true, "--directory": true, "--exclude": true, "--include": true, "--whitespace": true,
	}
	files := handoffCommandArgs(args, valueOpts)
	var out []string
	for _, f := range files {
		out = append(out, handoffPatchFilePaths(cwd, f)...)
	}
	return out
}

func handoffGoModifiedTargets(toks []string) []string {
	for i := 1; i < len(toks); i++ {
		if toks[i] == "mod" && i+1 < len(toks) && toks[i+1] == "tidy" {
			return []string{"go.mod", "go.sum"}
		}
		if toks[i] == "get" {
			return []string{"go.mod", "go.sum"}
		}
		if toks[i] == "work" && i+1 < len(toks) && toks[i+1] == "sync" {
			return []string{"go.work", "go.work.sum"}
		}
	}
	return nil
}

func handoffContactSedTargets(args []string) []string {
	return handoffSedTargets(args)
}

func handoffPerlTargets(args []string) []string {
	inPlace := false
	scriptNext := false
	scriptConsumed := false
	var files []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		if tok == "--" {
			files = append(files, args[i+1:]...)
			break
		}
		if scriptNext {
			scriptNext = false
			scriptConsumed = true
			continue
		}
		if tok == "-e" || tok == "-E" {
			scriptNext = true
			continue
		}
		if strings.HasPrefix(tok, "--") {
			if strings.HasPrefix(tok, "--in-place") {
				inPlace = true
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			flags := tok[1:]
			for idx := 0; idx < len(flags); idx++ {
				switch flags[idx] {
				case 'i':
					inPlace = true
				case 'e', 'E':
					scriptNext = true
				case 'I', 'M', 'm':
					if idx == len(flags)-1 {
						i++
					}
				}
			}
			continue
		}
		if !scriptConsumed {
			scriptConsumed = true
			continue
		}
		files = append(files, tok)
	}
	if !inPlace {
		return nil
	}
	return files
}

func handoffSedTargets(args []string) []string {
	inPlace := false
	hasScriptOpt := false
	scriptConsumed := false
	var files []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		switch {
		case tok == "--":
			files = append(files, args[i+1:]...)
			i = len(args)
		case tok == "--in-place" || strings.HasPrefix(tok, "--in-place="):
			inPlace = true
		case tok == "-e" || tok == "--expression" || tok == "-f" || tok == "--file":
			hasScriptOpt = true
			i++
		case strings.HasPrefix(tok, "-e") && len(tok) > 2:
			hasScriptOpt = true
		case strings.HasPrefix(tok, "-f") && len(tok) > 2:
			hasScriptOpt = true
		case strings.HasPrefix(tok, "--expression=") || strings.HasPrefix(tok, "--file="):
			hasScriptOpt = true
		case strings.HasPrefix(tok, "-") && tok != "-":
			if !strings.HasPrefix(tok, "--") {
				for _, r := range tok[1:] {
					if r == 'i' {
						inPlace = true
					}
					if r == 'e' || r == 'f' {
						break
					}
				}
			}
		default:
			if !hasScriptOpt && !scriptConsumed {
				scriptConsumed = true
				continue
			}
			files = append(files, tok)
		}
	}
	if !inPlace {
		return nil
	}
	return files
}

// handoffBashModifiedTargets extracts file paths that common mutating shell
// commands touch (redirections, sed/perl -i, gofmt/goimports -w, git apply, go
// mod tidy/get, tee, cp/mv/install, touch/rm/truncate).
func handoffBashModifiedTargets(cmd string) []string {
	return handoffBashModifiedTargetsIn("", cmd)
}

func handoffBashModifiedTargetsIn(cwd, cmd string) []string {
	if strings.TrimSpace(cmd) == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		p := handoffCleanShellPath(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range handoffBashRedirectionTargets(cmd) {
		add(p)
	}
	for _, seg := range handoffShellSegments(cmd) {
		toks := handoffShellTokens(seg)
		if len(toks) == 0 {
			continue
		}
		for _, t := range toks {
			if strings.HasPrefix(t, "--output=") {
				add(strings.TrimPrefix(t, "--output="))
			}
		}
		switch handoffBaseCommand(toks[0]) {
		case "sed":
			for _, f := range handoffSedTargets(toks[1:]) {
				add(f)
			}
		case "perl":
			for _, f := range handoffPerlTargets(toks[1:]) {
				add(f)
			}
		case "gofmt", "goimports":
			if handoffHasShortFlag(toks[1:], 'w') {
				valueOpts := map[string]bool{"-r": true, "--rewrite": true, "-local": true, "-srcdir": true}
				for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
					add(t)
				}
			}
		case "tee":
			for _, t := range handoffCommandArgs(toks[1:], nil) {
				add(t)
			}
		case "cp", "mv", "install":
			valueOpts := map[string]bool{"-t": true, "--target-directory": true, "-S": true, "--suffix": true}
			args := handoffCommandArgs(toks[1:], valueOpts)
			if len(args) >= 1 {
				add(args[len(args)-1])
			}
		case "touch":
			valueOpts := map[string]bool{"-d": true, "--date": true, "-r": true, "--reference": true, "-t": true}
			for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
				add(t)
			}
		case "truncate":
			valueOpts := map[string]bool{"-s": true, "--size": true, "-r": true, "--reference": true}
			for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
				add(t)
			}
		case "rm":
			for _, t := range handoffCommandArgs(toks[1:], nil) {
				add(t)
			}
		case "git":
			if sub, rest, ok := handoffGitSubcommand(toks[1:]); ok && sub == "apply" {
				for _, p := range handoffGitApplyTargets(cwd, rest) {
					add(p)
				}
			}
		case "go":
			for _, p := range handoffGoModifiedTargets(toks) {
				add(p)
			}
		}
	}
	return out
}

func handoffModifiedTargets(name, rawArgs string) []string {
	return handoffModifiedTargetsIn("", name, rawArgs)
}

func handoffModifiedTargetsIn(cwd, name, rawArgs string) []string {
	var out []string
	var args map[string]any
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return out
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash":
		if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
			out = append(out, handoffBashModifiedTargetsIn(cwd, cmd)...)
		}
	case "run_code":
		code, _ := args["code"].(string)
		lang, _ := args["language"].(string)
		out = append(out, handoffRunCodeModifiedTargetsIn(cwd, lang, code)...)
	}
	for _, key := range []string{"path", "file_path", "filePath", "file", "target_file", "from", "to"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	for _, key := range []string{"patch", "diff"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, handoffPatchPaths(v)...)
		}
	}
	return out
}

func handoffTruncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		cut, _ := textutil.TruncateBytes(s, maxBytes)
		return cut
	}
	cut, _ := textutil.TruncateBytes(s, maxBytes-3)
	return cut + "…"
}

func handoffRedact(s string) string {
	if redacted, _ := security.RedactSecrets(s); redacted != "" {
		return redacted
	}
	return s
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func handoffArgsBrief(name, rawArgs string, maxBytes int) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &args)
	var s string
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash":
		cmd, _ := args["command"].(string)
		s = "$ " + oneLine(cmd, 400)
	case "run_code":
		code, _ := args["code"].(string)
		lang, _ := args["language"].(string)
		if strings.TrimSpace(lang) == "" {
			lang = "javascript"
		}
		s = fmt.Sprintf("language=%s code=%s", lang, oneLine(firstNonEmptyLine(code), 300))
	case "apply_patch":
		patch, _ := args["patch"].(string)
		if paths := handoffPatchPaths(patch); len(paths) > 0 {
			s = strings.Join(paths, ", ")
		} else {
			s = oneLine(rawArgs, 240)
		}
	default:
		if paths := handoffModifiedTargets(name, rawArgs); len(paths) > 0 {
			s = strings.Join(paths, ", ")
		} else {
			s = oneLine(rawArgs, 240)
		}
	}
	if strings.TrimSpace(s) == "" || strings.TrimSpace(s) == "$" {
		s = "{}"
	}
	s = handoffRedact(s)
	return handoffTruncateBytes(s, maxBytes)
}

func handoffResultBrief(result string, maxBytes int) string {
	lines := strings.Split(strings.ReplaceAll(result, "\r\n", "\n"), "\n")
	var picked []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		picked = append(picked, line)
		if len(picked) >= 2 {
			break
		}
	}
	if len(picked) == 0 {
		return handoffTruncateBytes("（无输出）", maxBytes)
	}
	brief := oneLine(strings.Join(picked, " / "), 400)
	brief = handoffRedact(brief)
	return handoffTruncateBytes(brief, maxBytes)
}

func handoffObservationFact(o turnToolObservation) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = "tool"
	}
	brief := handoffArgsBrief(o.Name, o.Args, 110)
	var line string
	switch {
	case !o.Completed:
		line = fmt.Sprintf("- `%s` %s：已发起调用，但在结果返回前触发上下文交接（若为写操作请先核对文件现状）。", name, brief)
	case o.IsError:
		line = fmt.Sprintf("- `%s` %s 失败：%s", name, brief, handoffResultBrief(o.Result, 160))
	default:
		line = fmt.Sprintf("- `%s` %s 成功：%s", name, brief, handoffResultBrief(o.Result, 160))
	}
	return handoffTruncateBytes(line, handoffFactMaxBytes)
}

func fitHandoffLines(lines []string, maxBytes int, omittedFmt string) string {
	if len(lines) == 0 || maxBytes <= 0 {
		return ""
	}
	noteReserve := 0
	if omittedFmt != "" {
		sample := fmt.Sprintf(omittedFmt, len(lines))
		if len(sample)+1 < maxBytes {
			noteReserve = len(sample) + 1
		}
	}
	lineBudget := maxBytes - noteReserve
	var b strings.Builder
	used, omitted := 0, 0
	for i, line := range lines {
		if used+len(line)+1 > lineBudget {
			omitted = len(lines) - i
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
		used += len(line) + 1
	}
	if omitted > 0 && omittedFmt != "" {
		note := fmt.Sprintf(omittedFmt, omitted)
		remaining := maxBytes - b.Len()
		if remaining < 0 {
			remaining = 0
		}
		note = handoffTruncateBytes(note, remaining)
		if note != "" {
			b.WriteString(note)
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func handoffGoalBody(targetGoal, sessionGoal string, maxBytes int) string {
	body := "- " + oneLine(targetGoal, 600)
	if sessionGoal != "" && sessionGoal != targetGoal {
		body += "\n- 会话目标：" + oneLine(sessionGoal, 400)
	}
	return handoffTruncateBytes(handoffRedact(body), maxBytes)
}

func handoffFilesBody(files []string, mutatingSuccess, unresolved, maxBytes int) string {
	if len(files) == 0 {
		if unresolved > 0 || mutatingSuccess > 0 {
			n := unresolved
			if n <= 0 {
				n = mutatingSuccess
			}
			msg := fmt.Sprintf("- 本回合有 %d 次 write/bash/run_code 成功调用但未能从参数解析出文件路径，请先核对工作区现状/已修改文件", n)
			return handoffTruncateBytes(msg, maxBytes)
		}
		return handoffTruncateBytes("- （本回合尚未记录到成功的文件修改）", maxBytes)
	}
	lines := make([]string, 0, len(files))
	for _, f := range files {
		lines = append(lines, "- `"+f+"`")
	}
	caveat := ""
	if unresolved > 0 {
		caveat = fmt.Sprintf("- 本回合另有 %d 次 write/bash/run_code 成功调用未能从参数解析出文件路径，请先核对工作区现状/已修改文件", unresolved)
	}
	bodyMax := maxBytes
	if caveat != "" {
		caveat = handoffTruncateBytes(caveat, maxBytes)
		bodyMax = maxBytes - len(caveat) - 1
		if bodyMax < 120 {
			bodyMax = maxBytes / 3
			caveatBudget := maxBytes - bodyMax - 1
			if caveatBudget < 0 {
				caveatBudget = 0
			}
			caveat = handoffTruncateBytes(caveat, caveatBudget)
			bodyMax = maxBytes - len(caveat) - 1
			if bodyMax < 0 {
				bodyMax = 0
			}
		}
	}
	body := fitHandoffLines(lines, bodyMax, "- 另有 %d 个文件未列出（摘要字节上限）")
	if caveat != "" {
		if body != "" {
			body += "\n"
		}
		body += caveat
	}
	if len(body) > maxBytes {
		body = handoffTruncateBytes(body, maxBytes)
	}
	return body
}

func buildHandoffFactsBody(observations []turnToolObservation, narration string, budget int) string {
	if budget <= 0 {
		return "- （交接摘要空间不足，工具事实未逐条展开）"
	}
	noteMax := 0
	if len(observations) > 0 {
		sample := fmt.Sprintf("- 另有 %d 次工具调用未逐条展开；工具输出不保存在会话归档分支中，仅本检查点摘要保留关键信息。", len(observations))
		noteMax = len(sample) + 1
	}
	linesBudget := budget - noteMax
	if linesBudget < 0 {
		linesBudget = 0
	}
	var chosen []string
	used, omitted := 0, 0
	for i := len(observations) - 1; i >= 0; i-- {
		line := handoffObservationFact(observations[i])
		if line == "" {
			continue
		}
		if used+len(line)+1 > linesBudget {
			omitted = i + 1
			break
		}
		chosen = append(chosen, line)
		used += len(line) + 1
	}
	var b strings.Builder
	if omitted > 0 {
		fmt.Fprintf(&b, "- 另有 %d 次工具调用未逐条展开；工具输出不保存在会话归档分支中，仅本检查点摘要保留关键信息。\n", omitted)
	}
	if len(observations) == 0 && strings.TrimSpace(narration) == "" {
		b.WriteString("- （上下文超限前未捕获到工具结果；请先核对工作区现状与已修改文件清单）\n")
	}
	for i := len(chosen) - 1; i >= 0; i-- {
		b.WriteString(chosen[i])
		b.WriteByte('\n')
	}
	if narration != "" {
		line := "- 交接前助手说明：" + handoffTruncateBytes(handoffRedact(oneLine(narration, 400)), handoffNarrationMaxBytes)
		if b.Len()+len(line)+1 <= budget {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	body := strings.TrimRight(b.String(), "\n")
	if body == "" {
		body = handoffTruncateBytes("- （上下文超限前未捕获到工具结果；请先核对工作区现状与已修改文件清单）", budget)
	}
	if len(body) > budget {
		body = handoffTruncateBytes(body, budget)
	}
	return body
}

// buildTurnHandoffSummary produces the deterministic structured checkpoint
// (original goal, modified files, confirmed facts, remaining steps) used to
// continue remaining turns in a clean context. Each section is budgeted before
// assembly so all four required sections always survive the 8 KiB cap.
func (e *Engine) buildTurnHandoffSummary(goal string, hs *turnHandoffState, handoffIndex int) string {
	observations, narration := hs.snapshotObservations()

	targetGoal := strings.TrimSpace(goal)
	sessionGoal := e.handoffSessionGoal()
	if targetGoal == "" {
		targetGoal = sessionGoal
	}
	if targetGoal == "" {
		targetGoal = "继续完成当前任务"
	}

	cwd := ""
	if e != nil {
		cwd = strings.TrimSpace(e.Cfg.Cwd)
	}
	var files []string
	seenFiles := map[string]bool{}
	mutatingSuccess, unresolvedMutations := 0, 0
	for _, o := range observations {
		if !o.Completed || o.IsError || !handoffCanMutateWorkspace(o.Name) {
			continue
		}
		mutatingSuccess++
		resolved := false
		for _, target := range handoffModifiedTargetsIn(cwd, o.Name, o.Args) {
			if target == "" {
				continue
			}
			resolved = true
			if seenFiles[target] {
				continue
			}
			seenFiles[target] = true
			files = append(files, target)
		}
		if !resolved {
			unresolvedMutations++
		}
	}

	title := fmt.Sprintf("回合检查点交接摘要（handoff %d/%d）", handoffIndex, maxTurnHandoffs)
	goalBody := handoffGoalBody(targetGoal, sessionGoal, handoffGoalMaxBytes)
	filesBody := handoffRedact(handoffFilesBody(files, mutatingSuccess, unresolvedMutations, handoffFilesMaxBytes))
	stepsBody := handoffRedact(fitHandoffLines(handoffRemainingSteps(e.handoffTodos()), handoffStepsMaxBytes, "- 另有 %d 条剩余步骤未列出（摘要字节上限）"))
	if strings.TrimSpace(stepsBody) == "" {
		stepsBody = "- 继续完成原始目标。"
	}

	var head strings.Builder
	head.WriteString(handoffSummaryTag)
	head.WriteString("\n")
	head.WriteString(title)
	head.WriteString("\n\n")
	head.WriteString("## 原始目标\n")
	head.WriteString(goalBody)
	head.WriteString("\n\n")
	head.WriteString("## 已修改文件清单\n")
	head.WriteString(filesBody)
	head.WriteString("\n\n")
	head.WriteString("## 已确认事实\n")
	prefix := head.String()
	suffix := "\n\n## 剩余步骤\n" + stepsBody + "\n" + handoffSummaryCloseTag

	factsBudget := handoffSummaryMaxBytes - len(prefix) - len(suffix) - handoffSummarySafetyBytes
	if factsBudget < handoffSummaryMinFacts {
		factsBudget = handoffSummaryMinFacts
	}
	factsBody := buildHandoffFactsBody(observations, narration, factsBudget)
	summary := prefix + factsBody + suffix
	if len(summary) > handoffSummaryMaxBytes {
		// Last-resort guard: only the facts body is shrunk so all four sections
		// and the closing tag always survive.
		allowed := handoffSummaryMaxBytes - len(prefix) - len(suffix)
		if allowed < 0 {
			allowed = 0
		}
		trimmedBudget := factsBudget - (len(summary) - handoffSummaryMaxBytes) - 16
		if trimmedBudget < 0 {
			trimmedBudget = 0
		}
		factsBody = buildHandoffFactsBody(observations, narration, trimmedBudget)
		if len(factsBody) > allowed {
			factsBody = handoffTruncateBytes(factsBody, allowed)
		}
		summary = prefix + factsBody + suffix
	}
	return summary
}

func buildHandoffContinuationPrompt(handoffIndex int, todos []tools.TodoItem) string {
	var b strings.Builder
	b.WriteString(handoffContinuationTag)
	b.WriteString("\n")
	fmt.Fprintf(&b, "本轮对话因上下文窗口超限已执行第 %d/%d 次无损检查点交接；先前对话消息已归档，工具输出详情仅以本检查点摘要保留，上下文现由上方结构化交接摘要与新指令组成。请直接基于交接摘要继续完成剩余步骤，不要重复已完成的工作或重复已成功的非幂等写入。\n", handoffIndex, maxTurnHandoffs)
	b.WriteString("剩余步骤：\n")
	for _, step := range handoffRemainingSteps(todos) {
		b.WriteString(step)
		b.WriteString("\n")
	}
	b.WriteString("完成后运行必要验证并给出最终结论。\n")
	b.WriteString(handoffContinuationCloseTag)
	return b.String()
}

// applyTurnHandoff archives the current context path behind the structured
// checkpoint summary, rebuilds Synth's Memory and Agent so the continuation runs
// in a clean context, and records the continuation as the new user node.
func (e *Engine) applyTurnHandoff(ctx context.Context, summary string, handoffIndex int) (string, error) {
	if e == nil || e.Tree == nil {
		return "", errors.New("当前没有活跃会话，无法执行上下文交接")
	}
	if _, compacted := e.Tree.Compact(summary, 0); compacted == 0 {
		return "", errors.New("上下文路径为空，无法执行上下文交接")
	}
	if err := e.syncMemoryFromTree(ctx, 0); err != nil {
		return "", err
	}
	cont := buildHandoffContinuationPrompt(handoffIndex, e.handoffTodos())
	e.Tree.Append("user", cont, "", 0)
	if err := e.RebuildAgent(); err != nil {
		return "", err
	}
	_ = e.saveSession()
	return cont, nil
}
