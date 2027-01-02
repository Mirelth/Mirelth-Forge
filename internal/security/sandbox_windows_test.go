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

func TestWindowsNativePlanUsesStrongestLevel(t *testing.T) {
	exe := windowsCmdExe(t)
	inside := t.TempDir()
	plan := PlanSandbox(quotedArgv(exe, "/c", "echo hi"), SandboxOptions{Cwd: inside})
	if windowsAppContainerAvailable() {
		if plan.Kind != SandboxAppContainer || plan.File == "" {
			t.Fatalf("native plan must use AppContainer when available: %+v", plan)
		}
		if !plan.WriteIsolated() || !plan.HasRealIsolation() {
			t.Fatalf("AppContainer must report read/write isolation: %+v", plan)
		}
		if !strings.Contains(plan.Note, "网络默认关闭") {
			t.Fatalf("note must document default network-off: %q", plan.Note)
		}
		return
	}
	if plan.Kind != SandboxRestrictedToken || plan.File == "" {
		t.Fatalf("without AppContainer the write-isolated token is the fallback: %+v", plan)
	}
	if !plan.WriteIsolated() || plan.HasRealIsolation() {
		t.Fatalf("restricted token is write-only: %+v", plan)
	}
	if !strings.Contains(plan.Note, "Everyone 可写目录仍可写") {
		t.Fatalf("note must document the Everyone-writable boundary: %q", plan.Note)
	}
}

func TestWindowsEnsureWriteACLIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	sid, err := windowsSandboxSIDFor(dir)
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
	plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo ok>inside.txt && echo %TEMP%>temp.txt"}, SandboxOptions{Cwd: inside})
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

	outsidePlan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo nope>" + outsideFile}, SandboxOptions{Cwd: inside})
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
	plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo x>" + target}, SandboxOptions{Cwd: inside})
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
	plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo ok>inside.txt"}, SandboxOptions{Cwd: dir})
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
	if plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo ok"}, SandboxOptions{Cwd: inside}); plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c",
				fmt.Sprintf("echo ok>marker-%d.txt", i)}, SandboxOptions{Cwd: inside})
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
	sid, err := windowsSandboxSIDFor(inside)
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
	want := SandboxJobObject
	if windowsAppContainerAvailable() {
		want = SandboxAppContainer
	} else if windowsSandboxAvailable() {
		want = SandboxRestrictedToken
	}
	kind := DetectSandbox()
	if kind != want {
		t.Fatalf("detection kind=%s, want %s", kind, want)
	}
	wantLabel := string(want)
	if want == SandboxAppContainer || want == SandboxRestrictedToken {
		wantLabel += windowsShellDegradedSuffix
	}
	label := SandboxStatusLabel()
	t.Logf("probe: detect=%s label=%q", kind, label)
	if label != wantLabel {
		t.Fatalf("status label=%q, want %q", label, wantLabel)
	}
	shellPlan := PlanSandbox("ls -la", SandboxOptions{Cwd: t.TempDir()})
	if shellPlan.File != "" || shellPlan.HasRealIsolation() || shellPlan.WriteIsolated() {
		t.Fatalf("shell plan must not claim isolation: %+v", shellPlan)
	}
}

func TestWindowsSandboxCommandLatency(t *testing.T) {
	inside := t.TempDir()
	exe := windowsCmdExe(t)
	plan := planRestrictedTokenSandboxArgv([]string{exe, "/d", "/v:off", "/c", "echo ok>latency.txt"}, SandboxOptions{Cwd: inside})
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

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsMSYSExecutableDetection(t *testing.T) {
	if bash := findGitBashForTest(t); !windowsIsMSYSExecutable(bash) {
		t.Fatalf("real Git Bash must be detected as MSYS: %s", bash)
	}
	native := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if windowsIsMSYSExecutable(native) {
		t.Fatalf("cmd.exe misclassified as MSYS: %s", native)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()

	// A native binary that merely lives under a directory named git/bin must not
	// lose write isolation.
	gitBin := filepath.Join(root, "work", "git", "bin")
	if err := os.MkdirAll(gitBin, 0o755); err != nil {
		t.Fatal(err)
	}
	nativeCopy := filepath.Join(gitBin, "python.exe")
	copyFileForTest(t, self, nativeCopy)
	if windowsIsMSYSExecutable(nativeCopy) {
		t.Fatalf("native PE under git/bin misclassified as MSYS: %s", nativeCopy)
	}

	// A real PE is decided by its imports even inside a real MSYS2 install root:
	// mingw64 Python is native and must keep its write isolation.
	msysRoot := filepath.Join(root, "msys64")
	msysRuntime := filepath.Join(msysRoot, "usr", "bin")
	if err := os.MkdirAll(msysRuntime, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(msysRuntime, "msys-2.0.dll"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	nativeUnderMSYS := filepath.Join(msysRoot, "mingw64", "bin", "python.exe")
	if err := os.MkdirAll(filepath.Dir(nativeUnderMSYS), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFileForTest(t, self, nativeUnderMSYS)
	if windowsIsMSYSExecutable(nativeUnderMSYS) {
		t.Fatalf("native PE under msys64/mingw64 misclassified as MSYS: %s", nativeUnderMSYS)
	}

	// Same for a real Git install root (runtime marker present).
	gitRoot := filepath.Join(root, "realgit")
	if err := os.MkdirAll(filepath.Join(gitRoot, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitRoot, "usr", "bin", "msys-2.0.dll"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	nativeUnderGit := filepath.Join(gitRoot, "bin", "python.exe")
	if err := os.MkdirAll(filepath.Dir(nativeUnderGit), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFileForTest(t, self, nativeUnderGit)
	if windowsIsMSYSExecutable(nativeUnderGit) {
		t.Fatalf("native PE under a real Git root misclassified as MSYS: %s", nativeUnderGit)
	}

	// Non-PE files fall back to anchored install-root markers: an msys64
	// interpreter whose image cannot be parsed is still MSYS.
	msysPython := filepath.Join(msysRoot, "usr", "bin", "python.exe")
	if err := os.WriteFile(msysPython, []byte("not-a-pe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !windowsIsMSYSExecutable(msysPython) {
		t.Fatalf("non-PE msys64 interpreter not detected: %s", msysPython)
	}

	// Cygwin install marker (bin/cygwin1.dll), non-PE file.
	cygRoot := filepath.Join(root, "cygwin64", "bin")
	if err := os.MkdirAll(cygRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cygRoot, "cygwin1.dll"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	cygPython := filepath.Join(cygRoot, "python.exe")
	if err := os.WriteFile(cygPython, []byte("not-a-pe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !windowsIsMSYSExecutable(cygPython) {
		t.Fatalf("cygwin64 interpreter not detected: %s", cygPython)
	}
}

func TestWindowsPEImportsDetectsMSYSRuntime(t *testing.T) {
	bash := filepath.Join(os.Getenv("ProgramFiles"), "Git", "usr", "bin", "bash.exe")
	if _, err := os.Stat(bash); err != nil {
		t.Skip("no Git usr/bin/bash.exe")
	}
	libs, err := windowsPEImports(bash)
	if err != nil {
		t.Fatalf("windowsPEImports: %v", err)
	}
	found := false
	for _, lib := range libs {
		if strings.EqualFold(lib, "msys-2.0.dll") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected msys-2.0.dll import for %s, got %v", bash, libs)
	}
}

func findGitBashForTest(t *testing.T) string {
	t.Helper()
	for _, p := range []string{
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\bash.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// PATH 上的 bash 可能是 System32 下的 WSL 启动器，不是 MSYS，需排除。
	if p, err := exec.LookPath("bash"); err == nil && p != "" &&
		!strings.Contains(strings.ToLower(p), `\windows\system32\`) {
		return p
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
	if !strings.Contains(plan.Note, "MSYS") || !strings.Contains(plan.Note, "降级") {
		t.Fatalf("bash plan note must explain the MSYS degradation: %q", plan.Note)
	}
}

func TestWindowsMSYSLauncherDetection(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr", "bin", "msys-2.0.dll"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A native PE named like an MSYS launcher under an install root is MSYS: it
	// execs the runtime from that root even though its own imports are native.
	launcher := filepath.Join(root, "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFileForTest(t, self, launcher)
	if !windowsIsMSYSExecutable(launcher) {
		t.Fatalf("launcher basename under an MSYS root not detected: %s", launcher)
	}
	// The same native PE under a non-launcher name stays native.
	native := filepath.Join(root, "bin", "python.exe")
	copyFileForTest(t, self, native)
	if windowsIsMSYSExecutable(native) {
		t.Fatalf("native PE under an MSYS root misclassified: %s", native)
	}
	// The real Git launcher if installed.
	realLauncher := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
	if _, err := os.Stat(realLauncher); err == nil && !windowsIsMSYSExecutable(realLauncher) {
		t.Fatalf("real Git launcher not detected as MSYS: %s", realLauncher)
	}
}

func TestWindowsPerWorkspaceSIDAndEnvSanitize(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	sidA1, err := windowsSandboxSIDFor(dirA)
	if err != nil {
		t.Fatalf("windowsSandboxSIDFor(A): %v", err)
	}
	sidA2, err := windowsSandboxSIDFor(strings.ToUpper(dirA))
	if err != nil {
		t.Fatalf("windowsSandboxSIDFor(upper A): %v", err)
	}
	sidB, err := windowsSandboxSIDFor(dirB)
	if err != nil {
		t.Fatalf("windowsSandboxSIDFor(B): %v", err)
	}
	if !sidA1.Equals(sidA2) {
		t.Fatalf("same workspace with different casing must yield identical SID: %s vs %s", sidA1, sidA2)
	}
	if sidA1.Equals(sidB) {
		t.Fatalf("distinct workspaces must yield distinct restricted-token SIDs: %s", sidA1)
	}
	nameA, err := windowsAppContainerNameFor(dirA)
	if err != nil {
		t.Fatalf("windowsAppContainerNameFor(A): %v", err)
	}
	nameB, err := windowsAppContainerNameFor(dirB)
	if err != nil {
		t.Fatalf("windowsAppContainerNameFor(B): %v", err)
	}
	if nameA == nameB || len(nameA) > 64 || len(nameB) > 64 {
		t.Fatalf("AppContainer names must differ and fit 64 chars: %q vs %q", nameA, nameB)
	}
	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost/db")
	t.Setenv("MY_CUSTOM_TOKEN", "tok-secret")
	env := windowsSandboxEnv(dirA)
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "DATABASE_URL") || strings.Contains(joined, "MY_CUSTOM_TOKEN") {
		t.Fatalf("windowsSandboxEnv leaked sensitive host vars: %s", joined)
	}
	if !strings.Contains(joined, "TEMP="+dirA) {
		t.Fatalf("windowsSandboxEnv missing TEMP override: %s", joined)
	}
}
