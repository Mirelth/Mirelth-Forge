//go:build windows

package security

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// daclACEs returns the DACL ACE list in SDDL form. SetNamedSecurityInfo marks
// the DACL as auto-inherited (AI) when it re-applies an inherited ACL, so the
// control flags are ignored and only the ACE list is compared.
func daclACEs(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		t.Fatalf("读取 DACL %s 失败：%v", path, err)
	}
	sddl := sd.String()
	idx := strings.Index(sddl, "D:")
	if idx < 0 {
		return ""
	}
	rest := sddl[idx+2:]
	if i := strings.Index(rest, "("); i >= 0 {
		return rest[i:]
	}
	return rest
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

func TestWindowsGrantWriteACLAndRestore(t *testing.T) {
	dir := t.TempDir()
	sid, err := windowsSandboxSID()
	if err != nil {
		t.Fatalf("windowsSandboxSID: %v", err)
	}
	before := daclACEs(t, dir)
	backup, err := windowsGrantWriteACL(dir, sid)
	if err != nil {
		t.Fatalf("windowsGrantWriteACL: %v", err)
	}
	if granted := daclACEs(t, dir); granted == before {
		t.Fatal("grant must change the directory DACL")
	}
	backup.restore()
	if restored := daclACEs(t, dir); restored != before {
		t.Fatalf("restore must return the original DACL\n got %s\nwant %s", restored, before)
	}
}

func TestWindowsSandboxPlanDegradesHonestly(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	plan := planRestrictedTokenSandbox("echo hi", SandboxOptions{Cwd: missing})
	if plan.Kind != SandboxJobObject {
		t.Fatalf("kind=%s, want jobobject-only degradation", plan.Kind)
	}
	if plan.HasRealIsolation() {
		t.Fatalf("degraded plan must not claim isolation: %+v", plan)
	}
	if !strings.Contains(plan.Note, "无文件系统与网络隔离") {
		t.Fatalf("degraded note must state the missing isolation: %q", plan.Note)
	}
}

func TestWindowsTargetArgv(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quoted := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "' 'a b'"
	argv := windowsTargetArgv(quoted)
	if len(argv) != 2 || argv[0] != exe || argv[1] != "a b" {
		t.Fatalf("quoted argv not decoded: %#v", argv)
	}
	shell := windowsTargetArgv("echo hi")
	if len(shell) < 3 || shell[0] != "cmd.exe" || shell[len(shell)-1] != "echo hi" {
		t.Fatalf("plain command must go through the shell: %#v", shell)
	}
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

	if plan := PlanSandbox("echo hi", SandboxOptions{Cwd: inside}); plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable on this host: %s (%s)", plan.Kind, plan.Note)
	}
	before := daclACEs(t, inside)

	run := func(command string) (string, error) {
		plan := PlanSandbox(command, SandboxOptions{Cwd: inside})
		if plan.Kind != SandboxRestrictedToken {
			t.Fatalf("sandbox degraded between runs: %s", plan.Kind)
		}
		child := exec.Command(plan.File, plan.Args...)
		child.Dir = inside
		out, err := child.CombinedOutput()
		return string(out), err
	}

	out, err := run("echo ok>inside.txt")
	if err != nil {
		t.Fatalf("write inside cwd must succeed: %v (%s)", err, out)
	}
	data, err := os.ReadFile(filepath.Join(inside, "inside.txt"))
	if err != nil || !strings.Contains(string(data), "ok") {
		t.Fatalf("inside.txt missing or wrong: %q err=%v", data, err)
	}

	out, err = run("echo nope>" + outsideFile)
	if err == nil {
		t.Fatalf("write outside writable roots must fail, got success: %s", out)
	}
	if _, statErr := os.Stat(outsideFile); statErr == nil {
		t.Fatalf("sandboxed child escaped into %s", outsideFile)
	}

	if after := daclACEs(t, inside); after != before {
		t.Fatal("wrapper must restore the cwd DACL after the child exits")
	}
}

func TestDetectSandboxWindowsIsHonest(t *testing.T) {
	kind := DetectSandbox()
	switch kind {
	case SandboxRestrictedToken:
		plan := PlanSandbox("echo hi", SandboxOptions{Cwd: t.TempDir()})
		if plan.File == "" || !plan.WriteIsolated() {
			t.Fatalf("restricted-token detection must produce a wrapper plan: %+v", plan)
		}
		if plan.HasRealIsolation() {
			t.Fatalf("write-only isolation must not skip run_code approval: %+v", plan)
		}
	case SandboxJobObject:
		plan := PlanSandbox("echo hi", SandboxOptions{Cwd: t.TempDir()})
		if plan.HasRealIsolation() {
			t.Fatalf("jobobject-only must not claim isolation: %+v", plan)
		}
		if !strings.Contains(plan.Note, "无文件系统与网络隔离") {
			t.Fatalf("jobobject-only note must be honest: %q", plan.Note)
		}
	default:
		t.Fatalf("unexpected Windows sandbox kind: %s", kind)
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

	plan := PlanSandbox("echo ok>inside.txt", SandboxOptions{Cwd: dir})
	if plan.Kind != SandboxRestrictedToken {
		t.Skipf("restricted-token sandbox unavailable: %s", plan.Kind)
	}
	child := exec.Command(plan.File, plan.Args...)
	child.Dir = dir
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("sandboxed write into an OWNER RIGHTS directory must work: %v (%s)", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "inside.txt")); err != nil {
		t.Fatalf("inside.txt missing: %v", err)
	}
}
