//go:build windows

package security

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func quotedArgv(parts ...string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

func windowsCmdExe(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if _, err := os.Stat(exe); err != nil {
		t.Skipf("cmd.exe unavailable: %v", err)
	}
	return exe
}

// runSandboxPlan executes a plan exactly like the bash/run_code callers would.
func runSandboxPlan(t *testing.T, plan SandboxPlan, dir string) (string, error) {
	t.Helper()
	if plan.File == "" {
		t.Fatalf("plan has no launcher: %+v", plan)
	}
	child := exec.Command(plan.File, plan.Args...)
	child.Dir = dir
	out, err := child.CombinedOutput()
	return string(out), err
}

func TestWindowsSandboxSIDIsStableCapabilitySID(t *testing.T) {
	first, err := windowsSandboxSID()
	if err != nil {
		t.Fatalf("windowsSandboxSID: %v", err)
	}
	second, err := windowsSandboxSID()
	if err != nil {
		t.Fatalf("windowsSandboxSID(second): %v", err)
	}
	if !first.Equals(second) {
		t.Fatalf("capability SID must be stable: %s vs %s", first, second)
	}
	if !strings.HasPrefix(first.String(), "S-1-5-21-") {
		t.Fatalf("capability SID shape unexpected: %s", first)
	}
}

func TestWindowsSandboxTokenBuilds(t *testing.T) {
	token, err := windowsSandboxToken()
	if err != nil {
		t.Fatalf("windowsSandboxToken: %v", err)
	}
	defer token.Close()
	if token == 0 {
		t.Fatal("empty token returned")
	}
}

func TestWindowsNativeArgv(t *testing.T) {
	exe := windowsCmdExe(t)
	argv, ok := windowsNativeArgv(quotedArgv(exe, "/c", "echo hi"))
	if !ok || len(argv) != 3 || argv[0] != exe {
		t.Fatalf("native argv not decoded: %#v ok=%v", argv, ok)
	}
	for _, shell := range []string{"echo hi", "ls -la", "git status", ""} {
		if _, ok := windowsNativeArgv(shell); ok {
			t.Fatalf("shell command must not be treated as native argv: %q", shell)
		}
	}
}

func TestWindowsShellPlanDegradesToJobObject(t *testing.T) {
	inside := t.TempDir()
	plan := PlanSandbox("echo hi", SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxJobObject {
		t.Fatalf("shell plan kind=%s, want jobobject-only", plan.Kind)
	}
	if plan.File != "" || plan.HasRealIsolation() || plan.WriteIsolated() {
		t.Fatalf("degraded shell plan must not claim isolation: %+v", plan)
	}
	if !strings.Contains(plan.Note, "无文件系统与网络隔离") {
		t.Fatalf("shell plan must state the missing isolation: %q", plan.Note)
	}
}

func TestWindowsNativePlanIsWriteIsolated(t *testing.T) {
	exe := windowsCmdExe(t)
	inside := t.TempDir()
	plan := PlanSandbox(quotedArgv(exe, "/c", "echo hi"), SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxRestrictedToken || plan.File == "" {
		t.Fatalf("native plan must use the write-isolated wrapper: %+v", plan)
	}
	if !plan.WriteIsolated() {
		t.Fatal("native plan must report write isolation")
	}
	if plan.HasRealIsolation() {
		t.Fatal("write-only isolation must keep the approval gate")
	}
	if !strings.Contains(plan.Note, "Everyone 可写目录仍可写") {
		t.Fatalf("note must document the Everyone-writable boundary: %q", plan.Note)
	}
}

func TestWindowsEnsureWriteACLIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	sid, err := windowsSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := windowsEnsureWriteACL(dir, sid); err != nil {
		t.Fatalf("first grant: %v", err)
	}
	first := daclString(t, dir)
	if !strings.Contains(first, sid.String()) {
		t.Fatalf("capability SID missing from DACL: %s", first)
	}
	start := time.Now()
	if err := windowsEnsureWriteACL(dir, sid); err != nil {
		t.Fatalf("second grant: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("idempotent grant must be fast, took %v", elapsed)
	}
	if second := daclString(t, dir); second != first {
		t.Fatalf("second grant changed the DACL:\n got %s\nwant %s", second, first)
	}
}

func daclString(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		t.Fatalf("读取 DACL %s 失败：%v", path, err)
	}
	return sd.String()
}

func TestWindowsSandboxRunsChildWithWriteIsolation(t *testing.T) {
	inside := t.TempDir()
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("no user cache dir: %v", err)
	}
	outside, err := os.MkdirTemp(cacheDir, "forge-sandbox-outside-*")
	if err != nil {
		t.Skipf("cannot create outside dir: %v", err)
	}
	defer os.RemoveAll(outside)
	outsideFile := filepath.Join(outside, "escaped.txt")
	probe := filepath.Join(outside, "probe.txt")
	if err := os.WriteFile(probe, []byte("probe"), 0o600); err != nil {
		t.Skipf("current user cannot write %s: %v", outside, err)
	}
	_ = os.Remove(probe)

	exe := windowsCmdExe(t)
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo ok>inside.txt && echo %TEMP%>temp.txt"), SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable on this host: %s (%s)", plan.Kind, plan.Note)
	}

	out, err := runSandboxPlan(t, plan, inside)
	if err != nil {
		t.Fatalf("write inside cwd must succeed: %v (%s)", err, out)
	}
	data, err := os.ReadFile(filepath.Join(inside, "inside.txt"))
	if err != nil || !strings.Contains(string(data), "ok") {
		t.Fatalf("inside.txt missing or wrong: %q err=%v", data, err)
	}
	tmp, err := os.ReadFile(filepath.Join(inside, "temp.txt"))
	if err != nil || !strings.Contains(string(tmp), "forge-sbx-") {
		t.Fatalf("child TMP/TEMP must point at the private sandbox temp dir: %q err=%v", tmp, err)
	}

	outsidePlan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo nope>"+outsideFile), SandboxOptions{Cwd: inside})
	out, err = runSandboxPlan(t, outsidePlan, inside)
	if err == nil {
		t.Fatalf("write outside writable roots must fail, got success: %s", out)
	}
	if _, statErr := os.Stat(outsideFile); statErr == nil {
		t.Fatalf("sandboxed child escaped into %s", outsideFile)
	}
}

func TestWindowsEveryoneWritableEscapeIsDocumented(t *testing.T) {
	inside := t.TempDir()
	outside := t.TempDir()
	everyone, err := windows.StringToSid(everyoneSID)
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(everyone),
		},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(outside, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatalf("set Everyone DACL: %v", err)
	}

	exe := windowsCmdExe(t)
	target := filepath.Join(outside, "everyone.txt")
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo x>"+target), SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	out, err := runSandboxPlan(t, plan, inside)
	if err != nil {
		// Dropping Everyone from the restricting SIDs would make writes fail,
		// but reads/traversal break too; see the note. If this ever succeeds in
		// being blocked, the note must be updated before this test changes.
		t.Fatalf("documented Everyone-writable boundary changed: %v (%s)", err, out)
	}
	if _, statErr := os.Stat(target); statErr != nil {
		t.Fatalf("Everyone-writable dir should be writable inside the sandbox: %v", statErr)
	}
}

func TestWindowsSandboxHandlesOwnerOnlyDACL(t *testing.T) {
	dir := t.TempDir()
	ownerRights, err := windows.StringToSid("S-1-3-4")
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(ownerRights),
		},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		t.Fatalf("set owner-only DACL: %v", err)
	}

	exe := windowsCmdExe(t)
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo ok>inside.txt"), SandboxOptions{Cwd: dir})
	if plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	out, err := runSandboxPlan(t, plan, dir)
	if err != nil {
		t.Fatalf("sandboxed write into an OWNER RIGHTS directory must work: %v (%s)", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "inside.txt")); err != nil {
		t.Fatalf("inside.txt missing: %v", err)
	}
}

func TestWindowsSandboxConcurrentCommands(t *testing.T) {
	inside := t.TempDir()
	exe := windowsCmdExe(t)
	if plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo ok"), SandboxOptions{Cwd: inside}); plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c",
				fmt.Sprintf("echo ok>marker-%d.txt", i)), SandboxOptions{Cwd: inside})
			child := exec.Command(plan.File, plan.Args...)
			child.Dir = inside
			out, err := child.CombinedOutput()
			if err != nil {
				errs[i] = err
				t.Logf("concurrent run %d failed: %v (%s)", i, err, out)
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent sandboxed command %d failed: %v", i, err)
		}
	}
	acl := daclString(t, inside)
	sid, err := windowsSandboxSID()
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(acl, sid.String()); count != 2 {
		// One ACE from the capability SID plus one inherited/duplicate entry is
		// expected; more would mean every concurrent run re-added an ACE.
		t.Fatalf("capability SID appears %d times in the DACL: %s", count, acl)
	}
}

func TestDetectSandboxWindowsIsHonest(t *testing.T) {
	if kind := DetectSandbox(); kind != SandboxJobObject {
		t.Fatalf("shell-level detection kind=%s, want jobobject-only", kind)
	}
	if label := SandboxStatusLabel(); label != "jobobject-only" {
		t.Fatalf("status label=%q, want jobobject-only", label)
	}
	shellPlan := PlanSandbox("ls -la", SandboxOptions{Cwd: t.TempDir()})
	if shellPlan.File != "" || shellPlan.HasRealIsolation() || shellPlan.WriteIsolated() {
		t.Fatalf("shell plan must not claim isolation: %+v", shellPlan)
	}
}

func TestWindowsSandboxCommandLatency(t *testing.T) {
	inside := t.TempDir()
	exe := windowsCmdExe(t)
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo ok>latency.txt"), SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	measure := func() time.Duration {
		start := time.Now()
		out, err := runSandboxPlan(t, plan, inside)
		if err != nil {
			t.Fatalf("sandboxed run failed: %v (%s)", err, out)
		}
		return time.Since(start)
	}
	first := measure()
	second := measure()
	t.Logf("sandboxed command latency: first=%v second=%v", first, second)
	if second > 5*time.Second {
		t.Fatalf("repeated sandboxed command must reuse the ACL grant, took %v", second)
	}
}

func TestWindowsMSYSExecutableDetection(t *testing.T) {
	msys := []string{
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\sh.exe`,
		`C:\Program Files\Git\cmd\git.exe`,
		`C:\Program Files\Git\mingw64\bin\bash.exe`,
		`C:\tools\bash.exe`,
	}
	for _, p := range msys {
		if !windowsIsMSYSExecutable(p) {
			t.Errorf("expected MSYS executable: %s", p)
		}
	}
	native := []string{
		`C:\Python314\python.exe`,
		`C:\Windows\System32\cmd.exe`,
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
	}
	for _, p := range native {
		if windowsIsMSYSExecutable(p) {
			t.Errorf("native executable misclassified as MSYS: %s", p)
		}
	}
}

func findGitBashForTest(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("bash"); err == nil && p != "" {
		return p
	}
	for _, p := range []string{
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\bash.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Skip("no Git Bash found")
	return ""
}

func TestWindowsBashPlanDegradesToJobObject(t *testing.T) {
	bash := findGitBashForTest(t)
	plan := PlanSandbox(quotedArgv(bash, "-lc", "echo ok"), SandboxOptions{Cwd: t.TempDir()})
	if plan.Kind != SandboxJobObject || plan.File != "" || plan.WriteIsolated() || plan.HasRealIsolation() {
		t.Fatalf("MSYS bash must degrade to jobobject-only: %+v", plan)
	}
	if !strings.Contains(plan.Note, "0xC0000142") {
		t.Fatalf("bash plan note must explain the crash: %q", plan.Note)
	}
}
