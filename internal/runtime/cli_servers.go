package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// rpcSyncWriter serializes JSON-RPC frames written by both the server loop and
// ask_user requests emitted from tool execution.
type rpcSyncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w *rpcSyncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// rpcAskIO multiplexes one JSON-RPC stream: responses addressed to ask-user-*
// are routed to the suspended tool call, everything else is forwarded unchanged
// to ServeRPCStream. It also observes initialize/cancel/shutdown frames so an
// ask can only suspend a client that advertised capability and can always be
// released.
type rpcAskIO struct {
	reader      *io.PipeReader
	writer      *rpcSyncWriter
	mu          sync.Mutex
	seq         int
	waiters     map[string]chan rpcFrame
	closed      bool
	closedCh    chan struct{}
	supportsAsk bool
	askTimeout  time.Duration
	releaseErr  error
}

const defaultRPCAskTimeout = 5 * time.Minute

func newRPCAskIO(in io.Reader, out io.Writer) *rpcAskIO {
	pr, pw := io.Pipe()
	x := &rpcAskIO{
		reader:     pr,
		writer:     &rpcSyncWriter{mu: &sync.Mutex{}, w: out},
		waiters:    map[string]chan rpcFrame{},
		closedCh:   make(chan struct{}),
		askTimeout: defaultRPCAskTimeout,
	}
	go x.pump(in, pw)
	return x
}

func (x *rpcAskIO) pump(in io.Reader, pw *io.PipeWriter) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if x.route(line) {
			continue
		}
		if _, err := pw.Write(append(line, '\n')); err != nil {
			break
		}
	}
	x.close()
	_ = pw.Close()
}

func (x *rpcAskIO) route(line []byte) bool {
	var frame rpcFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return false
	}
	switch frame.Method {
	case "initialize":
		var p struct {
			Capabilities struct {
				AskUser  bool `json:"askUser"`
				AskUser2 bool `json:"ask_user"`
			} `json:"capabilities"`
		}
		if len(frame.Params) > 0 {
			_ = json.Unmarshal(frame.Params, &p)
		}
		x.mu.Lock()
		x.supportsAsk = p.Capabilities.AskUser || p.Capabilities.AskUser2
		x.mu.Unlock()
		return false
	case "cancel", "shutdown":
		// Release any suspended ask before the server loop handles the frame;
		// the frame itself is still forwarded unchanged.
		x.releasePending(fmt.Errorf("RPC %s released the pending ask_user request", frame.Method))
		return false
	}
	if frame.Method != "" || frame.ID == nil {
		return false
	}
	id, ok := frame.ID.(string)
	if !ok || !strings.HasPrefix(id, "ask-user-") {
		return false
	}
	x.mu.Lock()
	ch := x.waiters[id]
	delete(x.waiters, id)
	x.mu.Unlock()
	if ch == nil {
		return false
	}
	ch <- frame
	return true
}

func (x *rpcAskIO) releasePending(err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.releaseErr == nil {
		x.releaseErr = err
	}
	for id, ch := range x.waiters {
		close(ch)
		delete(x.waiters, id)
	}
}

func (x *rpcAskIO) close() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		return
	}
	x.closed = true
	if x.releaseErr == nil {
		x.releaseErr = errors.New("RPC 客户端已断开，无法回答 ask_user")
	}
	close(x.closedCh)
	for id, ch := range x.waiters {
		close(ch)
		delete(x.waiters, id)
	}
}

func (x *rpcAskIO) ask(ctx context.Context, req tools.AskUserRequest) (tools.AskUserResponse, error) {
	x.mu.Lock()
	if x.closed {
		reason := x.releaseErr
		x.mu.Unlock()
		if reason != nil {
			return tools.AskUserResponse{SelectedIndex: -1}, reason
		}
		return tools.AskUserResponse{SelectedIndex: -1}, errors.New("RPC 客户端已断开，无法回答 ask_user")
	}
	if !x.supportsAsk {
		x.mu.Unlock()
		return tools.AskUserResponse{SelectedIndex: -1}, tools.ErrAskUserUnavailable
	}
	x.seq++
	id := fmt.Sprintf("ask-user-%d", x.seq)
	ch := make(chan rpcFrame, 1)
	x.releaseErr = nil
	x.waiters[id] = ch
	x.mu.Unlock()

	payload, err := json.Marshal(rpcServerRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "ask_user/request",
		Params: map[string]any{
			"question":      req.Question,
			"options":       req.Options,
			"allowFreeText": req.AllowFreeText,
		},
	})
	if err == nil {
		_, err = x.writer.Write(append(payload, '\n'))
	}
	if err != nil {
		x.mu.Lock()
		delete(x.waiters, id)
		x.mu.Unlock()
		return tools.AskUserResponse{SelectedIndex: -1}, err
	}

	remove := func() {
		x.mu.Lock()
		delete(x.waiters, id)
		x.mu.Unlock()
	}
	timeout := x.askTimeout
	if timeout <= 0 {
		timeout = defaultRPCAskTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		remove()
		return tools.AskUserResponse{SelectedIndex: -1}, ctx.Err()
	case <-timer.C:
		remove()
		return tools.AskUserResponse{SelectedIndex: -1}, fmt.Errorf("timed out after %s waiting for the RPC ask_user response", timeout)
	case <-x.closedCh:
		x.mu.Lock()
		reason := x.releaseErr
		x.mu.Unlock()
		if reason != nil {
			return tools.AskUserResponse{SelectedIndex: -1}, reason
		}
		return tools.AskUserResponse{SelectedIndex: -1}, errors.New("RPC 客户端已断开，无法回答 ask_user")
	case frame, ok := <-ch:
		if !ok {
			x.mu.Lock()
			reason := x.releaseErr
			x.mu.Unlock()
			if reason != nil {
				return tools.AskUserResponse{SelectedIndex: -1}, reason
			}
			return tools.AskUserResponse{SelectedIndex: -1}, errors.New("RPC 客户端已断开，无法回答 ask_user")
		}
		if frame.Error != nil {
			return tools.AskUserResponse{SelectedIndex: -1}, fmt.Errorf("RPC ask_user 失败：%s", frame.Error.Message)
		}
		var resp tools.AskUserResponse
		if err := json.Unmarshal(frame.Result, &resp); err != nil {
			return tools.AskUserResponse{SelectedIndex: -1}, fmt.Errorf("RPC ask_user 响应无效：%v", err)
		}
		return resp, nil
	}
}

// ServeRPCWithAskUser runs the JSON-RPC server with a structured ask_user
// bridge: the client receives ask_user/request and answers with a normal
// JSON-RPC response carrying {answer, selectedIndex, freeText}.
// startHeadlessCronTicker drains due cron/background notifications in headless
// server modes (AG-UI, RPC, ACP, MCP) only when a live delivery callback is
// available (explicit onDue or eng.SetHeadlessNotifier). Without a live
// sink, notifications stay queued in eng so the next RunTurn delivers them
// instead of silently discarding them to stderr.
func startHeadlessCronTicker(ctx context.Context, eng *Engine, onDue func(notice string)) func() {
	if eng == nil {
		return func() {}
	}
	interval := 5 * time.Second
	if raw := strings.TrimSpace(os.Getenv("FORGE_CRON_TICK_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			interval = time.Duration(ms) * time.Millisecond
		}
	}
	tCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-tCtx.Done():
				return
			case <-tk.C:
				notify := onDue
				if notify == nil {
					notify = eng.headlessNotifier()
				}
				if notify == nil {
					// Preserve queued cron/background notices for the next RunTurn.
					continue
				}
				if notices := eng.TakeIdleNotifications(); strings.TrimSpace(notices) != "" {
					notify(notices)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func ServeRPCWithAskUser(ctx context.Context, cfg config.Config) int {
	x := newRPCAskIO(os.Stdin, os.Stdout)
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
		AskUser: x.ask,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "RPC 初始化失败：%v\n", err)
		return 1
	}
	defer eng.Close()
	stopCron := startHeadlessCronTicker(ctx, eng, nil)
	defer stopCron()
	if err := ServeRPCStream(ctx, eng, x.reader, x.writer); err != nil {
		fmt.Fprintf(os.Stderr, "RPC 错误：%v\n", err)
		return 1
	}
	return 0
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	h := strings.ToLower(strings.Trim(host, "[]"))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func ServeAGUI(ctx context.Context, cfg config.Config, addr, token string) int {
	cfg.PromptSurface = "agui"
	if token == "" {
		token = strings.TrimSpace(os.Getenv("FORGE_AGUI_TOKEN"))
	}
	if token == "" {
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
			fmt.Fprintln(os.Stderr, i18n.T("[security] 未设置 --agui-token / FORGE_AGUI_TOKEN，已自动收敛监听地址为 ")+addr)
		} else if !isLoopbackListenAddr(addr) {
			fmt.Fprintf(os.Stderr, i18n.T("拒绝在非回环地址 %s 上无认证启动 AG-UI 服务；请设置 --agui-token 或 FORGE_AGUI_TOKEN\n"), addr)
			return 1
		}
	}

	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			return tools.ChoiceNo
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, i18n.T("初始化 AG-UI 服务失败：%v\n"), err)
		return 1
	}
	defer eng.Close()
	stopCron := startHeadlessCronTicker(ctx, eng, nil)
	defer stopCron()

	readTimeout := 30 * time.Second
	if raw := strings.TrimSpace(os.Getenv("FORGE_AGUI_READ_TIMEOUT_SEC")); raw != "" {
		if n, perr := strconv.Atoi(raw); perr == nil && n > 0 {
			readTimeout = time.Duration(n) * time.Second
		}
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           eng.NewAGUIMuxWithAuth(token),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       readTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	fmt.Printf(i18n.T("Forge · Powered by Mirelth-Synth %s AG-UI SSE 服务监听于 http://%s/agui\n"), synth.Version, addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, i18n.T("AG-UI 服务异常：%v\n"), err)
		return 1
	}
	return 0
}
