package browser

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
)

func programSession(f *fakeCDP) *Session { return fakeSession(f) }

func runProgram(t *testing.T, s *Session, code string, opts ProgramOptions) *ptc.Result {
	t.Helper()
	if opts.Timeout == 0 {
		opts.Timeout = 10 * time.Second
	}
	res, err := s.RunProgram(testCtx(t), code, opts)
	if err != nil {
		t.Fatalf("RunProgram: %v", err)
	}
	return res
}

func TestProgramMultiStepNavigationWaitActExtract(t *testing.T) {
	button := &fakeNode{Backend: 1, Tag: "button", Name: "Sign in"}
	email := &fakeNode{Backend: 2, Tag: "input", Name: "Email", Type: "email"}
	password := &fakeNode{Backend: 3, Tag: "input", Name: "Password", Password: true}
	ready := &fakeNode{Backend: 4, Tag: "div", Role: "paragraph", Text: "Ready"}
	f := newFakeCDP(button, email, password, ready)
	s := programSession(f)

	code := `
page.goto("https://1.1.1.1/login");
const els = page.observe();
let email = null, pw = null, btn = null;
for (let i = 0; i < els.length; i++) {
  const e = els[i];
  if (e.tag === "input" && e.type === "email") email = e;
  if (e.type === "password") pw = e;
  if (e.role === "button") btn = e;
}
page.fill({ref: email.ref}, "a@b.c");
page.fill({ref: pw.ref}, "hunter2");
page.click({ref: btn.ref});
page.waitFor({text: "Ready"}, {timeout: 2000});
console.log("step done");
({ email: page.extract({ref: email.ref}), pw: page.extract({ref: pw.ref}), button: btn.ref });
`
	res := runProgram(t, s, code, ProgramOptions{MaxOps: 50})
	if !strings.Contains(res.Output, "step done") {
		t.Fatalf("console output missing: %q", res.Output)
	}
	for _, want := range []string{`"email":"a@b.c"`, `"pw":"[REDACTED]"`, `"button":"@e1"`} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("output %q missing %q", res.Output, want)
		}
	}
	if strings.Contains(res.Output, "hunter2") {
		t.Fatalf("program output leaked the password: %q", res.Output)
	}
	if password.Value != "hunter2" || password.FillCount != 1 {
		t.Fatalf("password node = %+v, want fill applied", password)
	}
	if !button.Clicked || button.FillCount != 0 {
		t.Fatalf("button node = %+v, want clicked once", button)
	}
	if email.Value != "a@b.c" {
		t.Fatalf("email value = %q", email.Value)
	}
	if res.Operations < 7 {
		t.Fatalf("operations = %d, want at least 7", res.Operations)
	}
}

func TestProgramOperationLimitTerminates(t *testing.T) {
	f := newFakeCDP(&fakeNode{Backend: 1, Tag: "button", Name: "Submit"})
	s := programSession(f)
	_, err := s.RunProgram(testCtx(t), `for (let i = 0; i < 50; i++) { page.observe(); }`, ProgramOptions{
		Timeout: 10 * time.Second,
		MaxOps:  3,
	})
	if err == nil {
		t.Fatal("expected the operation quota to terminate the program")
	}
	le, ok := ptc.IsLimit(err)
	if !ok || le.Kind != ptc.LimitOperations {
		t.Fatalf("error = %v, want LimitOperations", err)
	}
	if !strings.Contains(le.Detail, "3") {
		t.Fatalf("limit detail = %q, want the configured quota", le.Detail)
	}
}

func TestProgramWallClockLimit(t *testing.T) {
	f := newFakeCDP(&fakeNode{Backend: 1, Tag: "button", Name: "Submit"})
	s := programSession(f)
	start := time.Now()
	_, err := s.RunProgram(testCtx(t), `page.waitFor(5000);`, ProgramOptions{
		Timeout: 200 * time.Millisecond,
		MaxOps:  10,
	})
	if err == nil {
		t.Fatal("expected the wall-clock limit to terminate the program")
	}
	le, ok := ptc.IsLimit(err)
	if !ok || le.Kind != ptc.LimitTimeout {
		t.Fatalf("error = %v, want LimitTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("program took %s, wall-clock limit did not apply", elapsed)
	}
}

func TestProgramPasswordRedactionAcrossConsole(t *testing.T) {
	password := &fakeNode{Backend: 1, Tag: "input", Name: "Password", Password: true, Value: "initial-secret"}
	f := newFakeCDP(password)
	s := programSession(f)
	code := `
page.goto("https://1.1.1.1/");
const els = page.observe();
let pw = null;
for (let i = 0; i < els.length; i++) { if (els[i].type === "password") pw = els[i]; }
console.log("observe value=" + pw.value);
page.fill(pw, "typed-secret");
console.log("extract value=" + page.extract(pw));
page.extract(pw);
`
	res := runProgram(t, s, code, ProgramOptions{MaxOps: 20})
	if strings.Contains(res.Output, "initial-secret") || strings.Contains(res.Output, "typed-secret") {
		t.Fatalf("password leaked into program output: %q", res.Output)
	}
	if strings.Count(res.Output, Redacted) < 2 {
		t.Fatalf("output = %q, want redacted markers", res.Output)
	}
}

func TestProgramSSRFPolicyStillApplies(t *testing.T) {
	f := newFakeCDP(&fakeNode{Backend: 1, Tag: "button", Name: "Submit"})
	s := programSession(f)
	code := `
let msg = "";
try { page.goto("http://127.0.0.1:8080/admin"); } catch (e) { msg = String(e); }
msg;
`
	res := runProgram(t, s, code, ProgramOptions{MaxOps: 10})
	if !strings.Contains(res.Output, "拒绝访问") {
		t.Fatalf("output = %q, want SSRF rejection", res.Output)
	}
	for _, m := range f.methods {
		if m == "Page.navigate" {
			t.Fatalf("blocked navigation reached CDP: methods=%v", f.methods)
		}
	}
}

func TestProgramWaitForSelectorAndFunction(t *testing.T) {
	ready := &fakeNode{Backend: 1, Tag: "div", Role: "paragraph", Text: "Ready", Attrs: map[string]string{"id": "ready"}}
	f := newFakeCDP(ready)
	s := programSession(f)
	code := `
page.waitFor("#ready", {timeout: 2000});
let n = 0;
page.waitFor(function () { n++; return n >= 2; }, {timeout: 2000});
"waited";
`
	res := runProgram(t, s, code, ProgramOptions{MaxOps: 10})
	if !strings.Contains(res.Output, "waited") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestProgramScreenshotUsesSaver(t *testing.T) {
	f := newFakeCDP(&fakeNode{Backend: 1, Tag: "button", Name: "Submit"})
	s := programSession(f)
	saved := 0
	res, err := s.RunProgram(context.Background(), `page.screenshot();`, ProgramOptions{
		Timeout: 10 * time.Second,
		MaxOps:  5,
		SaveScreenshot: func(png []byte) (string, string, error) {
			saved++
			if string(png[:8]) != "\x89PNG\r\n\x1a\n" {
				t.Fatalf("screenshot is not a PNG: %q", png)
			}
			return "/tmp/shot.png", "deadbeef", nil
		},
	})
	if err != nil {
		t.Fatalf("RunProgram: %v", err)
	}
	if saved != 1 || !strings.Contains(res.Output, "/tmp/shot.png") {
		t.Fatalf("saved=%d output=%q", saved, res.Output)
	}
}
