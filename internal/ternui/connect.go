// Package ternui renders Mirelth-Forge's interactive chat, models browser,
// eval scorecard, and session branch tree natively over the Tern Surface
// Protocol (TSP) using github.com/stencil-hq/tern/sdk/go/tern. Outside Tern
// (or when TERN_TSP=0 / --no-surface is set) every entry point returns ran=false
// so Forge falls back seamlessly to its existing ANSI TUI or plain text CLI.
package ternui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/stencil-hq/tern/sdk/go/tern"
)

// AppName is the machine-readable app identifier announced in TSP hello and
// OSC 7501 program status reports so Tern recognizes Forge panes natively.
const AppName = "forge"

// StatusState matches Tern's OSC 7501 Program Status Protocol states.
type StatusState string

const (
	StateIdle    StatusState = "idle"
	StateWorking StatusState = "working"
	StateBlocked StatusState = "blocked"
	StateDone    StatusState = "done"
	StateError   StatusState = "error"
)

// StatusBlocker matches Tern's OSC 7501 blocker kinds when State is StateBlocked.
type StatusBlocker string

const (
	BlockerPermission StatusBlocker = "permission"
	BlockerQuestion   StatusBlocker = "question"
	BlockerAuth       StatusBlocker = "auth"
)

// StatusReport describes one OSC 7501 status update.
type StatusReport struct {
	State    StatusState
	Blocker  StatusBlocker
	Progress *int
	Model    string
	Msg      string
	Tokens   uint64
}

// Connect opens a TSP session announcing app="forge". It returns
// tern.ErrUnsupported when TERN_TSP=0, stdin/stdout are not terminals, or the
// host terminal does not answer the TSP hello query.
func Connect(ctx context.Context, version string, features ...string) (*tern.Session, error) {
	return ConnectWithOptions(ctx, tern.Options{
		App:      AppName,
		Version:  version,
		Features: features,
	})
}

// ConnectWithOptions attaches App="forge" if unset and dials TSP with opts.
func ConnectWithOptions(ctx context.Context, opts tern.Options) (*tern.Session, error) {
	if opts.App == "" {
		opts.App = AppName
	}
	return tern.Connect(ctx, opts)
}

// FormatOSC7501 formats an OSC 7501 Program Status Protocol escape sequence
// matching Tern's parser (lib/term/src/status.rs): colon-delimited key=value
// pairs, with msg base64-encoded.
func FormatOSC7501(r StatusReport) string {
	state := r.State
	if state == "" {
		state = StateIdle
	}
	var b strings.Builder
	b.WriteString("\x1b]7501;state=")
	b.WriteString(string(state))
	b.WriteString(":app=")
	b.WriteString(AppName)
	if state == StateBlocked && r.Blocker != "" {
		b.WriteString(":kind=")
		b.WriteString(string(r.Blocker))
	}
	if r.Progress != nil {
		p := *r.Progress
		if p < 0 {
			p = 0
		}
		if p > 100 {
			p = 100
		}
		b.WriteString(":progress=")
		b.WriteString(strconv.Itoa(p))
	}
	if m := sanitizeOSCValue(r.Model, 96); m != "" {
		b.WriteString(":model=")
		b.WriteString(m)
	}
	if r.Tokens > 0 {
		b.WriteString(":tokens=")
		b.WriteString(strconv.FormatUint(r.Tokens, 10))
	}
	if msg := strings.TrimSpace(r.Msg); msg != "" {
		// Trim to keep encoded msg well within Tern's 2048-byte limit.
		runes := []rune(msg)
		if len(runes) > 320 {
			msg = string(runes[:320])
		}
		// Control characters — C0, C1 (0x80–0x9F) and the rest — would break
		// the escape framing, so they become spaces before encoding.
		clean := strings.Map(func(ch rune) rune {
			if unicode.IsControl(ch) {
				return ' '
			}
			return ch
		}, msg)
		b.WriteString(":msg=")
		b.WriteString(base64.StdEncoding.EncodeToString([]byte(clean)))
	}
	b.WriteString("\x1b\\")
	return b.String()
}

// EmitStatus writes an OSC 7501 status sequence to w (ignoring nil w).
func EmitStatus(w io.Writer, r StatusReport) {
	if w == nil {
		return
	}
	_, _ = io.WriteString(w, FormatOSC7501(r))
}

// FormatOSC7577 formats an authenticated OSC 7577 Program Resume Protocol
// sequence matching Tern's verifier and formatter (lib/term/src/resume.rs):
// pid and time are Unix integers — time is Unix *seconds* (the verifier allows
// ±60s clock skew, TIME_WINDOW) — argv elements are standard base64 with empty
// elements elided, cwd is base64 when non-blank, and mac is the lowercase hex
// sha256 of the payload plus ":" plus the token. Returns empty string if token
// is empty, pid <= 0, timeSec <= 0, or argv is empty.
func FormatOSC7577(pid int, timeSec int64, argv []string, cwd, token string) string {
	token = strings.TrimSpace(token)
	if token == "" || pid <= 0 || timeSec <= 0 || len(argv) == 0 {
		return ""
	}
	var body strings.Builder
	fmt.Fprintf(&body, "pid=%d:time=%d:argv=", pid, timeSec)
	for i, arg := range argv {
		if i > 0 {
			body.WriteByte(',')
		}
		if arg != "" {
			body.WriteString(base64.StdEncoding.EncodeToString([]byte(arg)))
		}
	}
	if strings.TrimSpace(cwd) != "" {
		body.WriteString(":cwd=")
		body.WriteString(base64.StdEncoding.EncodeToString([]byte(cwd)))
	}
	payload := body.String()
	sum := sha256.New()
	sum.Write([]byte(payload))
	sum.Write([]byte(":"))
	sum.Write([]byte(token))
	mac := hex.EncodeToString(sum.Sum(nil))
	return "\x1b]7577;" + payload + ":mac=" + mac + "\x1b\\"
}

// EmitResume registers `forge --resume <sessionID>` with Tern via OSC 7577
// when OSC7577_TOKEN is armed in the environment. The reported time is the
// current Unix time in seconds, per the resume protocol.
func EmitResume(w io.Writer, sessionID, cwd string) {
	if w == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	tok := os.Getenv("OSC7577_TOKEN")
	if tok == "" {
		return
	}
	exe := "forge"
	if self, err := os.Executable(); err == nil && self != "" {
		exe = self
	}
	seq := FormatOSC7577(os.Getpid(), time.Now().Unix(), []string{exe, "--resume", sessionID}, cwd, tok)
	if seq != "" {
		_, _ = io.WriteString(w, seq)
	}
}

func sanitizeOSCValue(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, ch := range s {
		if b.Len() >= maxLen {
			break
		}
		// OSC 7501 values disallow ':' delimiters, control runes (C0 and C1)
		// and spaces. Rune-wise so multi-byte UTF-8 is never split.
		if ch <= 0x20 || ch == 0x7f || ch == ':' || unicode.IsControl(ch) {
			continue
		}
		b.WriteRune(ch)
	}
	return b.String()
}
