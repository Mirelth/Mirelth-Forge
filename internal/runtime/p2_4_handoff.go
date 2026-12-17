package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// P2-4 single-turn overflow handoff limits and framing tags.
const (
	maxTurnHandoffs        = 2
	contextRedlinePercent  = 90
	handoffSummaryMaxBytes = 8000
	handoffFactMaxRunes    = 260
	handoffMaxObservations = 16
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
	contextLength int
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
	if estimateChatTokens(messages)*100 >= p.contextLength*contextRedlinePercent {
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

func handoffMutatingTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "write_file", "edit_file", "apply_patch", "create_file", "delete_file", "move_file", "rename_file":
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
	for _, raw := range strings.Split(patch, "\n") {
		line := strings.TrimSpace(raw)
		var p string
		switch {
		case strings.HasPrefix(line, "+++ "):
			p = strings.TrimPrefix(line, "+++ ")
		case strings.HasPrefix(line, "--- "):
			p = strings.TrimPrefix(line, "--- ")
		case strings.HasPrefix(line, "*** Update File: "):
			p = strings.TrimPrefix(line, "*** Update File: ")
		case strings.HasPrefix(line, "*** Add File: "):
			p = strings.TrimPrefix(line, "*** Add File: ")
		case strings.HasPrefix(line, "*** Delete File: "):
			p = strings.TrimPrefix(line, "*** Delete File: ")
		default:
			continue
		}
		if p = handoffCleanPatchPath(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func handoffModifiedTargets(name, rawArgs string) []string {
	var out []string
	var args map[string]any
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return out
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

func handoffResultBrief(result string) string {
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
		return "（无输出）"
	}
	brief := oneLine(strings.Join(picked, " / "), handoffFactMaxRunes)
	if redacted, _ := security.RedactSecrets(brief); redacted != "" {
		brief = redacted
	}
	return brief
}

func handoffObservationFact(o turnToolObservation) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = "tool"
	}
	brief := oneLine(o.Args, 180)
	if brief == "" {
		brief = "{}"
	}
	switch {
	case !o.Completed:
		return fmt.Sprintf("- `%s` %s：已发起调用，但在结果返回前触发上下文交接（若为写操作请先核对文件现状）。", name, brief)
	case o.IsError:
		return fmt.Sprintf("- `%s` %s 失败：%s", name, brief, handoffResultBrief(o.Result))
	default:
		return fmt.Sprintf("- `%s` %s 成功：%s", name, brief, handoffResultBrief(o.Result))
	}
}

// buildTurnHandoffSummary produces the deterministic structured checkpoint
// (original goal, modified files, confirmed facts, remaining steps) used to
// continue remaining turns in a clean context.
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

	var files []string
	seenFiles := map[string]bool{}
	for _, o := range observations {
		if !o.Completed || o.IsError || !handoffMutatingTool(o.Name) {
			continue
		}
		for _, target := range handoffModifiedTargets(o.Name, o.Args) {
			if seenFiles[target] {
				continue
			}
			seenFiles[target] = true
			files = append(files, target)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "回合检查点交接摘要（handoff %d/%d）\n\n", handoffIndex, maxTurnHandoffs)
	b.WriteString("## 原始目标\n- ")
	b.WriteString(oneLine(targetGoal, 600))
	b.WriteString("\n")
	if sessionGoal != "" && sessionGoal != targetGoal {
		b.WriteString("- 会话目标：")
		b.WriteString(oneLine(sessionGoal, 400))
		b.WriteString("\n")
	}

	b.WriteString("\n## 已修改文件清单\n")
	if len(files) == 0 {
		b.WriteString("- （本回合尚未记录到成功的文件修改）\n")
	} else {
		for _, f := range files {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
	}

	b.WriteString("\n## 已确认事实\n")
	if len(observations) == 0 && narration == "" {
		b.WriteString("- （上下文超限前未捕获到工具结果；请先核对工作区现状与已修改文件清单）\n")
	}
	if len(observations) > handoffMaxObservations {
		fmt.Fprintf(&b, "- 更早的 %d 次工具调用已省略，完整记录保留在会话归档分支。\n", len(observations)-handoffMaxObservations)
		observations = observations[len(observations)-handoffMaxObservations:]
	}
	for _, o := range observations {
		b.WriteString(handoffObservationFact(o))
		b.WriteString("\n")
	}
	if narration != "" {
		fmt.Fprintf(&b, "- 交接前助手说明：%s\n", oneLine(narration, 400))
	}

	b.WriteString("\n## 剩余步骤\n")
	for _, step := range handoffRemainingSteps(e.handoffTodos()) {
		b.WriteString(step)
		b.WriteString("\n")
	}

	body := strings.TrimSpace(b.String())
	if redacted, _ := security.RedactSecrets(body); redacted != "" {
		body = redacted
	}
	wrapped := handoffSummaryTag + "\n" + body + "\n" + handoffSummaryCloseTag
	limit := handoffSummaryMaxBytes - len(handoffSummaryCloseTag) - 48
	if trunc, cut := textutil.TruncateBytes(wrapped, limit); cut {
		wrapped = trunc + "\n…(交接摘要已截断)\n" + handoffSummaryCloseTag
	}
	return wrapped
}

func buildHandoffContinuationPrompt(handoffIndex int, todos []tools.TodoItem) string {
	var b strings.Builder
	b.WriteString(handoffContinuationTag)
	b.WriteString("\n")
	fmt.Fprintf(&b, "本轮对话因上下文窗口超限已执行第 %d/%d 次无损检查点交接；先前消息已归档，上下文现由上方结构化交接摘要与新指令组成。请直接基于交接摘要继续完成剩余步骤，不要重复已完成的工作或重复已成功的非幂等写入。\n", handoffIndex, maxTurnHandoffs)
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
