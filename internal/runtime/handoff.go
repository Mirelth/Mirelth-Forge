package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
	toolCalls    []session.ToolCall
	toolResults  []session.ToolResult
	usage        session.NodeUsage
	hasUsage     bool
	currentCalls int
	handoffs     int
	narration    string
}

const maxPersistedToolResultRunes = 4000

func extractOutputRef(content string) string {
	idx := strings.Index(content, "out_")
	if idx < 0 {
		return ""
	}
	end := idx + 4
	for end < len(content) {
		c := content[end]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_' {
			end++
			continue
		}
		break
	}
	if end <= idx+4 {
		return ""
	}
	return content[idx:end]
}

func (s *turnHandoffState) recordRoundUsage(inTok, outTok, cacheRead, cacheCreate int, costUSD float64) {
	if s == nil {
		return
	}
	if inTok == 0 && outTok == 0 && cacheRead == 0 && cacheCreate == 0 && costUSD == 0 {
		return
	}
	s.mu.Lock()
	s.hasUsage = true
	s.usage.InputTokens += inTok
	s.usage.OutputTokens += outTok
	s.usage.CacheReadTokens += cacheRead
	s.usage.CacheCreationTokens += cacheCreate
	s.usage.CostUSD += costUSD
	s.mu.Unlock()
}

func (s *turnHandoffState) snapshotTrajectory() ([]session.ToolCall, []session.ToolResult, *session.NodeUsage) {
	if s == nil {
		return nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var calls []session.ToolCall
	if len(s.toolCalls) > 0 {
		calls = append([]session.ToolCall(nil), s.toolCalls...)
	}
	var results []session.ToolResult
	if len(s.toolResults) > 0 {
		results = append([]session.ToolResult(nil), s.toolResults...)
	}
	var usage *session.NodeUsage
	if s.hasUsage {
		u := s.usage
		usage = &u
	}
	return calls, results, usage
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
	s.recordToolExecutionDetailed(id, name, args, result, isErr, 0, 0)
}

func (s *turnHandoffState) recordToolExecutionDetailed(id, name, args, result string, isErr bool, startedAtMs, durationMs int64) {
	if s == nil {
		return
	}
	preview, truncated := textutil.TruncateRunes(result, maxPersistedToolResultRunes)
	outputRef := extractOutputRef(result)
	errCode := ""
	if isErr {
		errCode = "tool_error"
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
	s.toolCalls = append(s.toolCalls, session.ToolCall{
		ID:        id,
		Name:      name,
		Arguments: args,
		StartedAt: startedAtMs,
	})
	s.toolResults = append(s.toolResults, session.ToolResult{
		CallID:     id,
		Name:       name,
		Content:    preview,
		OutputRef:  outputRef,
		Truncated:  truncated,
		IsError:    isErr,
		ErrorCode:  errCode,
		DurationMs: durationMs,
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

// handoffGitStatusFiles lists workspace changes (including untracked files)
// from `git status --porcelain`, bounded by a short timeout, so a handoff never
// loses files modified outside tool-call argument parsing.
func handoffGitStatusFiles(cwd string) []string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", cwd, "-c", "core.quotePath=false", "status", "--porcelain", "-uall", "--", ".")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		rest := strings.TrimSpace(line[3:])
		if idx := strings.Index(rest, " -> "); idx >= 0 {
			rest = rest[idx+4:]
		}
		rest = strings.Trim(rest, `"`)
		rest = filepath.ToSlash(rest)
		if rest != "" && !seen[rest] {
			seen[rest] = true
			files = append(files, rest)
		}
	}
	return files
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

	bundle := e.BuildTurnHandoffBundle(goal, hs, handoffIndex)
	// Merge workspace changes reported by git status (including untracked files)
	// with the paths parsed from tool-call arguments.
	seenGit := make(map[string]bool, len(files))
	for _, f := range files {
		seenGit[normalizeGuardPath(f, cwd)] = true
	}
	for _, f := range handoffGitStatusFiles(cwd) {
		if !seenGit[normalizeGuardPath(f, cwd)] {
			seenGit[normalizeGuardPath(f, cwd)] = true
			files = append(files, f)
		}
	}
	if len(files) > 0 {
		filesBody = handoffRedact(handoffFilesBody(files, mutatingSuccess, unresolvedMutations, handoffFilesMaxBytes))
	}

	verified := make([]string, 0, len(bundle.VerifiedChecks))
	for _, cmd := range bundle.VerifiedChecks {
		verified = append(verified, "已验证命令: "+cmd)
	}
	// Build the markdown through the shared HandoffBundle.RenderMarkdown path
	// so checkpoint summaries and JSON bundles never drift.
	renderOne := func(factsBody string) string {
		rb := bundle
		rb.Goal = strings.TrimSpace(strings.TrimPrefix(goalBody, "- "))
		rb.ChangedFiles = []string{filesBody}
		rb.VerifiedChecks = verified
		rb.Facts = []string{factsBody}
		rb.Unresolved = []string{stepsBody}
		return rb.RenderMarkdown()
	}
	factsBudget := handoffSummaryMaxBytes - len(handoffSummaryTag) - 2 - len(title) - 2 - len(handoffSummaryCloseTag) - 1 - handoffSummarySafetyBytes
	if factsBudget < handoffSummaryMinFacts {
		factsBudget = handoffSummaryMinFacts
	}
	factsBody := buildHandoffFactsBody(observations, narration, factsBudget)
	summary := handoffSummaryTag + "\n" + title + "\n\n" + renderOne(factsBody) + "\n" + handoffSummaryCloseTag
	if len(summary) > handoffSummaryMaxBytes {
		over := len(summary) - handoffSummaryMaxBytes
		shrunk := factsBudget - over - 32
		if shrunk < 32 {
			shrunk = 32
		}
		factsBody = buildHandoffFactsBody(observations, narration, shrunk)
		summary = handoffSummaryTag + "\n" + title + "\n\n" + renderOne(factsBody) + "\n" + handoffSummaryCloseTag
	}
	if len(summary) > handoffSummaryMaxBytes {
		// Keep VerifiedChecks and all section headings; trim only the trailing
		// facts/steps bodies if a pathological goal/check list still overflows.
		rb := bundle
		rb.Goal = handoffTruncateBytes(strings.TrimSpace(strings.TrimPrefix(goalBody, "- ")), 600)
		rb.ChangedFiles = []string{handoffTruncateBytes(filesBody, 600)}
		rb.VerifiedChecks = verified
		rb.Facts = []string{handoffTruncateBytes(factsBody, 256)}
		rb.Unresolved = []string{handoffTruncateBytes(stepsBody, 600)}
		summary = handoffSummaryTag + "\n" + title + "\n\n" + rb.RenderMarkdown() + "\n" + handoffSummaryCloseTag
	}
	if len(summary) > handoffSummaryMaxBytes {
		summary = handoffTruncateBytes(summary, handoffSummaryMaxBytes-len(handoffSummaryCloseTag)) + "\n" + handoffSummaryCloseTag
	}
	return summary
}

// HandoffBundle is the typed, structured handoff artifact capturing the goal,
// modified files, verification commands run, confirmed facts, and unresolved
// steps for downstream turns or subagents.
type HandoffBundle struct {
	Goal           string   `json:"goal"`
	ChangedFiles   []string `json:"changedFiles,omitempty"`
	VerifiedChecks []string `json:"verifiedChecks,omitempty"`
	Facts          []string `json:"facts,omitempty"`
	Unresolved     []string `json:"unresolved,omitempty"`
	HandoffIndex   int      `json:"handoffIndex"`
}

// BuildTurnHandoffBundle extracts a structured HandoffBundle from the active
// turn's observations and todo state.
func (e *Engine) BuildTurnHandoffBundle(goal string, hs *turnHandoffState, handoffIndex int) HandoffBundle {
	obs, _ := hs.snapshotObservations()
	targetGoal := strings.TrimSpace(goal)
	if targetGoal == "" {
		targetGoal = e.handoffSessionGoal()
	}
	if targetGoal == "" {
		targetGoal = "继续完成当前任务"
	}
	cwd := ""
	if e != nil {
		cwd = strings.TrimSpace(e.Cfg.Cwd)
	}
	b := HandoffBundle{
		Goal:         handoffRedact(targetGoal),
		HandoffIndex: handoffIndex,
	}
	seenFiles := map[string]bool{}
	seenChecks := map[string]bool{}
	for _, o := range obs {
		if !o.Completed {
			continue
		}
		if !o.IsError && handoffCanMutateWorkspace(o.Name) {
			for _, f := range handoffModifiedTargetsIn(cwd, o.Name, o.Args) {
				if f != "" && !seenFiles[f] {
					seenFiles[f] = true
					b.ChangedFiles = append(b.ChangedFiles, handoffRedact(f))
				}
			}
		}
		if !o.IsError && strings.EqualFold(o.Name, "bash") {
			brief := handoffArgsBrief(o.Name, o.Args, 120)
			if brief != "" && !seenChecks[brief] {
				low := strings.ToLower(brief)
				if strings.Contains(low, "test") || strings.Contains(low, "vet") || strings.Contains(low, "build") || strings.Contains(low, "lint") || strings.Contains(low, "check") {
					seenChecks[brief] = true
					b.VerifiedChecks = append(b.VerifiedChecks, handoffRedact(brief))
				}
			}
		}
		if fact := handoffObservationFact(o); fact != "" && len(b.Facts) < 12 {
			b.Facts = append(b.Facts, handoffRedact(fact))
		}
	}
	b.Unresolved = handoffRemainingSteps(e.handoffTodos())
	return b
}

// RenderMarkdown renders the structured bundle as concise Markdown sections.
// Items may carry preformatted bullet lines (multi-line bodies); lines already
// starting with "- " are kept as-is so budgets/omission notes stay intact.
func (b HandoffBundle) RenderMarkdown() string {
	var sb strings.Builder
	writeLines := func(item string) {
		item = strings.TrimRight(item, "\n")
		for _, line := range strings.Split(item, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !strings.HasPrefix(line, "- ") {
				line = "- " + line
			}
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	sb.WriteString("## 原始目标\n")
	if strings.TrimSpace(b.Goal) != "" {
		writeLines(b.Goal)
		if b.HandoffIndex > 0 {
			fmt.Fprintf(&sb, "- （handoff #%d）\n", b.HandoffIndex)
		}
	} else {
		sb.WriteString("- 继续完成当前任务\n")
	}
	writeList := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&sb, "\n## %s\n", title)
		for _, item := range items {
			writeLines(item)
		}
	}
	writeList("已修改文件清单", b.ChangedFiles)
	writeList("已验证命令", b.VerifiedChecks)
	writeList("已确认事实", b.Facts)
	writeList("剩余步骤", b.Unresolved)
	return strings.TrimRight(sb.String(), "\n")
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
	e.checkpointProgressFromHandoff(summary, handoffIndex)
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
