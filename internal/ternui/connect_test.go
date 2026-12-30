package ternui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

func TestFormatOSC7501BasicStates(t *testing.T) {
	if got, want := FormatOSC7501(StatusReport{State: StateWorking}), "\x1b]7501;state=working:app=forge\x1b\\"; got != want {
		t.Fatalf("working status = %q, want %q", got, want)
	}
	if got, want := FormatOSC7501(StatusReport{}), "\x1b]7501;state=idle:app=forge\x1b\\"; got != want {
		t.Fatalf("empty state should default to idle: %q, want %q", got, want)
	}
	blocked := FormatOSC7501(StatusReport{State: StateBlocked, Blocker: BlockerPermission})
	if !strings.Contains(blocked, "state=blocked:app=forge:kind=permission") {
		t.Fatalf("blocked status missing blocker kind: %q", blocked)
	}
	if got := FormatOSC7501(StatusReport{State: StateBlocked}); strings.Contains(got, "kind=") {
		t.Fatalf("blocked without blocker should omit kind: %q", got)
	}
	for _, seq := range []string{
		FormatOSC7501(StatusReport{State: StateDone}),
		FormatOSC7501(StatusReport{State: StateError, Msg: "boom"}),
	} {
		if !strings.HasPrefix(seq, "\x1b]7501;") || !strings.HasSuffix(seq, "\x1b\\") {
			t.Fatalf("bad OSC framing: %q", seq)
		}
	}
}

func TestFormatOSC7501OptionalFields(t *testing.T) {
	neg, pos, mid := -5, 250, 42
	if got := FormatOSC7501(StatusReport{State: StateWorking, Progress: &neg}); !strings.Contains(got, "progress=0") {
		t.Fatalf("negative progress should clamp to 0: %q", got)
	}
	if got := FormatOSC7501(StatusReport{State: StateWorking, Progress: &pos}); !strings.Contains(got, "progress=100") {
		t.Fatalf("over-range progress should clamp to 100: %q", got)
	}
	if got := FormatOSC7501(StatusReport{State: StateWorking, Progress: &mid}); !strings.Contains(got, "progress=42") {
		t.Fatalf("progress missing: %q", got)
	}
	if got := FormatOSC7501(StatusReport{State: StateWorking, Model: "cla-opus:4 . 5\x01x"}); !strings.Contains(got, "model=cla-opus4.5x") {
		t.Fatalf("model value not sanitized (delimiters/controls must be dropped): %q", got)
	}
	if !strings.Contains(FormatOSC7501(StatusReport{State: StateDone, Tokens: 1234}), "tokens=1234") {
		t.Fatal("token count missing")
	}
	if got := FormatOSC7501(StatusReport{State: StateDone}); strings.Contains(got, "tokens=") {
		t.Fatalf("zero tokens should be omitted: %q", got)
	}
	// C1 control runes (0x80–0x9F) are dropped from model values just like
	// C0 controls and ':' delimiters.
	if got := FormatOSC7501(StatusReport{State: StateWorking, Model: "x\u0099y:z"}); !strings.Contains(got, "model=xyz") {
		t.Fatalf("C1 control not stripped from model: %q", got)
	}
}

func TestFormatOSC7501MsgEscaping(t *testing.T) {
	got := FormatOSC7501(StatusReport{State: StateWorking, Msg: "  a\nb\x01c  "})
	wantMsg := ":msg=" + base64.StdEncoding.EncodeToString([]byte("a b c"))
	if !strings.Contains(got, wantMsg) {
		t.Fatalf("msg should be trimmed, control bytes replaced with spaces and base64-encoded: %q", got)
	}
	// C1 controls (NEL, 0x85) are replaced with spaces too.
	c1 := FormatOSC7501(StatusReport{State: StateWorking, Msg: "a\u0085b"})
	wantC1 := ":msg=" + base64.StdEncoding.EncodeToString([]byte("a b"))
	if !strings.Contains(c1, wantC1) {
		t.Fatalf("C1 control not replaced with space: %q", c1)
	}
	if got := FormatOSC7501(StatusReport{State: StateWorking, Msg: "   \n "}); strings.Contains(got, "msg=") {
		t.Fatalf("whitespace-only msg should be omitted: %q", got)
	}
	long := FormatOSC7501(StatusReport{State: StateWorking, Msg: strings.Repeat("x", 400)})
	long = strings.TrimSuffix(long, "\x1b\\")
	idx := strings.Index(long, ":msg=")
	if idx < 0 {
		t.Fatal("long msg missing")
	}
	raw, err := base64.StdEncoding.DecodeString(long[idx+len(":msg="):])
	if err != nil {
		t.Fatalf("long msg not valid base64: %v", err)
	}
	if len(raw) != 320 {
		t.Fatalf("long msg should truncate to 320 runes, got %d bytes", len(raw))
	}
}

// resumeKeys mirrors resume.rs IMPLEMENTED_KEYS — the payload keys the Tern
// verifier knows; an authenticated report carrying anything else is rejected.
var resumeKeys = map[string]bool{
	"pid": true, "time": true, "mac": true, "argv": true, "cwd": true, "clear": true, "need": true,
}

// parseResume verifies a sequence against Tern's OSC 7577 contract
// (lib/term/src/resume.rs) and returns its payload fields:
//   - trailing ":mac=" followed by exactly 64 lowercase hex chars
//     (split_trailing_mac grammar)
//   - mac equals sha256(prefix + ":" + token), prefix being everything before
//     ":mac=" (module docs and Token::compute_mac)
//   - every payload key is an implemented key
//   - time and pid parse as positive decimal integers ([1-9][0-9]*, u64 range)
func parseResume(t *testing.T, seq, token string) map[string]string {
	t.Helper()
	if !strings.HasPrefix(seq, "\x1b]7577;") || !strings.HasSuffix(seq, "\x1b\\") {
		t.Fatalf("bad OSC framing: %q", seq)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b]7577;"), "\x1b\\")
	const macKey = ":mac="
	idx := strings.LastIndex(body, macKey)
	if idx < 0 || len(body)-idx != len(macKey)+64 {
		t.Fatalf("body must end with :mac=<64 lowercase hex>: %q", body)
	}
	prefix, mac := body[:idx], body[idx+len(macKey):]
	for i := 0; i < len(mac); i++ {
		c := mac[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			t.Fatalf("mac not lowercase [0-9a-f]{64}: %q", mac)
		}
	}
	sum := sha256.Sum256([]byte(prefix + ":" + token))
	if want := hex.EncodeToString(sum[:]); mac != want {
		t.Fatalf("mac mismatch: got %s, want %s", mac, want)
	}
	fields := map[string]string{}
	for _, pair := range strings.Split(prefix, ":") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			t.Fatalf("payload part %q has no '=' in %q", pair, prefix)
		}
		if !resumeKeys[k] {
			t.Fatalf("payload key %q outside IMPLEMENTED_KEYS — verifier rejects unknown keys", k)
		}
		fields[k] = v
	}
	for _, key := range []string{"pid", "time"} {
		v := fields[key]
		if v == "" || v[0] == '0' {
			t.Fatalf("%s must match [1-9][0-9]*: %q", key, v)
		}
		for i := 0; i < len(v); i++ {
			if v[i] < '0' || v[i] > '9' {
				t.Fatalf("%s not decimal: %q", key, v)
			}
		}
		if _, err := strconv.ParseUint(v, 10, 64); err != nil {
			t.Fatalf("%s not u64: %v", key, err)
		}
	}
	return fields
}

// assertResumeTimeInWindow checks a payload time lies within Tern's ±60s
// TIME_WINDOW of now and is therefore Unix *seconds*, not milliseconds.
func assertResumeTimeInWindow(t *testing.T, fields map[string]string) {
	t.Helper()
	tm, err := strconv.ParseInt(fields["time"], 10, 64)
	if err != nil {
		t.Fatalf("time %q not an integer: %v", fields["time"], err)
	}
	now := time.Now().Unix()
	if diff := tm - now; diff < -60 || diff > 60 {
		t.Fatalf("time %d is %d away from now %d — outside the ±60s window (seconds expected)", tm, diff, now)
	}
}

// Spec vectors are Tern's canonical examples from lib/term/src/resume.rs
// (mod tests, spec_valid_examples_verify_verbatim): SPEC_TOKEN
// "dummy-token-replace-me" at SPEC_TIME 1795543200. FormatOSC7577 must
// reproduce them byte for byte.
func TestFormatOSC7577SpecVectors(t *testing.T) {
	const specToken = "dummy-token-replace-me"
	const specTime = int64(1_795_543_200)

	nvim := "pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b"
	if got, want := FormatOSC7577(74877, specTime, []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"}, "", specToken), "\x1b]7577;"+nvim+"\x1b\\"; got != want {
		t.Fatalf("nvim spec vector mismatch:\n got %q\nwant %q", got, want)
	}

	lazygit := "pid=74877:time=1795543200:argv=bGF6eWdpdA==:cwd=L2hvbWUvdXNlci9zcmMvcHJvamVjdA==:mac=35cb909805c380336efd3689a125acc774a9dec8422a1d21492ebec06ca758e1"
	if got, want := FormatOSC7577(74877, specTime, []string{"lazygit"}, "/home/user/src/project", specToken), "\x1b]7577;"+lazygit+"\x1b\\"; got != want {
		t.Fatalf("lazygit spec vector mismatch:\n got %q\nwant %q", got, want)
	}

	wrap := "pid=90412:time=1795543200:argv=cmVzdW1lLXdyYXA=,c3No,ZGV2Ym94:mac=e76149d0ba54a83570ffab0583867dacdfa23928ba9d18604f0badea88b62b65"
	if got, want := FormatOSC7577(90412, specTime, []string{"resume-wrap", "ssh", "devbox"}, "", specToken), "\x1b]7577;"+wrap+"\x1b\\"; got != want {
		t.Fatalf("resume-wrap spec vector mismatch:\n got %q\nwant %q", got, want)
	}
}

func TestFormatOSC7577RoundTrip(t *testing.T) {
	argv := []string{"/usr/local/bin/forge", "--resume", "sess-42"}
	cwd := "/repo/work space"
	tok := "secret-token"
	seq := FormatOSC7577(4242, 1_700_000_000, argv, cwd, tok)
	fields := parseResume(t, seq, tok)
	if fields["pid"] != "4242" || fields["time"] != "1700000000" {
		t.Fatalf("pid/time wrong: %+v", fields)
	}
	encoded := strings.Split(fields["argv"], ",")
	if len(encoded) != len(argv) {
		t.Fatalf("argv count = %d, want %d", len(encoded), len(argv))
	}
	for i, enc := range encoded {
		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil || string(raw) != argv[i] {
			t.Fatalf("argv[%d] = %q, decode err %v", i, enc, err)
		}
	}
	rawCwd, err := base64.StdEncoding.DecodeString(fields["cwd"])
	if err != nil || string(rawCwd) != cwd {
		t.Fatalf("cwd = %q, decode err %v", fields["cwd"], err)
	}
}

func TestFormatOSC7577RejectsIncomplete(t *testing.T) {
	argv := []string{"forge"}
	if got := FormatOSC7577(1, 1, argv, "", ""); got != "" {
		t.Fatalf("empty token should yield no sequence, got %q", got)
	}
	if got := FormatOSC7577(0, 1, argv, "", "tok"); got != "" {
		t.Fatalf("pid <= 0 should yield no sequence, got %q", got)
	}
	if got := FormatOSC7577(1, 0, argv, "", "tok"); got != "" {
		t.Fatalf("timeMs <= 0 should yield no sequence, got %q", got)
	}
	if got := FormatOSC7577(1, 1, nil, "", "tok"); got != "" {
		t.Fatalf("empty argv should yield no sequence, got %q", got)
	}
	// Empty argv entries are emitted bare (no base64) and blank cwd is omitted.
	seq := FormatOSC7577(1, 1, []string{"", "x"}, "   ", "tok")
	fields := parseResume(t, seq, "tok")
	if fields["argv"] != ",eA==" {
		t.Fatalf("argv encoding = %q, want %q", fields["argv"], ",eA==")
	}
	if _, ok := fields["cwd"]; ok {
		t.Fatalf("blank cwd should be omitted, got %+v", fields)
	}
}

func TestEmitResume(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "")
	var buf bytes.Buffer
	EmitResume(&buf, "sess-77", "/tmp/proj")
	if buf.Len() != 0 {
		t.Fatal("resume emitted without OSC7577_TOKEN")
	}

	t.Setenv("OSC7577_TOKEN", "tok123")
	buf.Reset()
	EmitResume(&buf, "sess-77", "/tmp/proj")
	if buf.Len() == 0 {
		t.Fatal("resume not emitted with token armed")
	}
	fields := parseResume(t, buf.String(), "tok123")
	// The reported time must be current Unix seconds inside Tern's ±60s
	// TIME_WINDOW — millisecond timestamps fall ~50 years outside it.
	assertResumeTimeInWindow(t, fields)
	encoded := strings.Split(fields["argv"], ",")
	if len(encoded) < 3 {
		t.Fatalf("argv too short: %q", fields["argv"])
	}
	resume, err := base64.StdEncoding.DecodeString(encoded[1])
	if err != nil || string(resume) != "--resume" {
		t.Fatalf("argv[1] = %q (err %v), want --resume", encoded[1], err)
	}
	sid, err := base64.StdEncoding.DecodeString(encoded[2])
	if err != nil || string(sid) != "sess-77" {
		t.Fatalf("argv[2] = %q (err %v), want sess-77", encoded[2], err)
	}
	rawCwd, err := base64.StdEncoding.DecodeString(fields["cwd"])
	if err != nil || string(rawCwd) != "/tmp/proj" {
		t.Fatalf("cwd = %q (err %v)", fields["cwd"], err)
	}

	buf.Reset()
	EmitResume(&buf, "   ", "/tmp/proj")
	if buf.Len() != 0 {
		t.Fatal("resume emitted for blank session id")
	}
	EmitResume(nil, "sess-77", "/tmp/proj") // must not panic
	EmitStatus(nil, StatusReport{State: StateWorking})
}

func TestRunnersFallBackWithoutSurface(t *testing.T) {
	t.Setenv("TERN_TSP", "0")
	ctx := context.Background()

	if _, err := Connect(ctx, "test"); !errors.Is(err, tern.ErrUnsupported) {
		t.Fatalf("Connect with TERN_TSP=0 = %v, want ErrUnsupported", err)
	}
	if ran, code := RunChat(ctx, config.Config{}, "", nil, "test", false, ""); ran || code != 0 {
		t.Fatalf("RunChat fallback: ran=%v code=%d, want false/0", ran, code)
	}
	if ran, code := RunModels(ctx, "claude", "", 50, "test"); ran || code != 0 {
		t.Fatalf("RunModels fallback: ran=%v code=%d, want false/0", ran, code)
	}
	rep, ran := RunEval(ctx, "smoke", config.Config{}, nil, eval.RunOptions{}, "test")
	if ran {
		t.Fatal("RunEval fallback ran=true")
	}
	if rep.Total != 0 || rep.Passed != 0 {
		t.Fatalf("RunEval fallback report not zero-value: %+v", rep)
	}
	if ran, code := RunEvalCompare(ctx, eval.SuiteReport{SuiteName: "smoke"}, eval.SuiteReport{SuiteName: "smoke"}, "test"); ran || code != 0 {
		t.Fatalf("RunEvalCompare fallback: ran=%v code=%d, want false/0", ran, code)
	}

	dir := t.TempDir()
	tr := session.NewTree(dir)
	tr.Append("user", "hello", "", 0)
	if err := tr.Save(dir); err != nil {
		t.Fatalf("save session: %v", err)
	}
	cfg := config.Config{DataDir: dir, Cwd: dir}
	if ran, code := RunTree(ctx, cfg, tr.ID, "test"); ran || code != 0 {
		t.Fatalf("RunTree fallback: ran=%v code=%d, want false/0", ran, code)
	}
	if ran, code := RunTree(ctx, cfg, "", "test"); ran || code != 0 {
		t.Fatalf("RunTree latest-session fallback: ran=%v code=%d, want false/0", ran, code)
	}
	if ran, code := RunTree(ctx, cfg, "no-such-session", "test"); ran || code != 0 {
		t.Fatalf("RunTree unknown session: ran=%v code=%d, want false/0", ran, code)
	}
}
