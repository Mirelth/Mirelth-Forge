//go:build windows

package security

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

func requireAppContainer(t *testing.T) {
	t.Helper()
	if !windowsAppContainerAvailable() {
		t.Skip("AppContainer 在本机不可用（CreateAppContainerProfile 或容器内 CreateProcess 探测失败）")
	}
}

func TestWindowsAppContainerProfileSIDStable(t *testing.T) {
	requireAppContainer(t)
	first, err := windowsAppContainerSID()
	if err != nil {
		t.Fatalf("windowsAppContainerSID: %v", err)
	}
	second, err := windowsAppContainerSID()
	if err != nil {
		t.Fatalf("windowsAppContainerSID(second): %v", err)
	}
	if !first.Equals(second) {
		t.Fatalf("AppContainer SID must be stable: %s vs %s", first, second)
	}
	if !strings.HasPrefix(first.String(), "S-1-15-2-") {
		t.Fatalf("AppContainer SID shape unexpected: %s", first)
	}
	name, err := windowsAppContainerName()
	if err != nil {
		t.Fatal(err)
	}
	if len(name) > 64 {
		t.Fatalf("AppContainer profile name exceeds 64 characters: %q", name)
	}
}

func TestWindowsAppContainerProfileRecreate(t *testing.T) {
	requireAppContainer(t)
	before, err := windowsAppContainerSID()
	if err != nil {
		t.Fatal(err)
	}
	if err := windowsDeleteAppContainerProfile(); err != nil {
		t.Logf("profile delete skipped: %v", err)
	}
	after, err := windowsAppContainerSID()
	if err != nil {
		t.Fatalf("profile must be recreated on demand: %v", err)
	}
	if !before.Equals(after) {
		t.Fatalf("profile SID changed after recreation: %s vs %s", before, after)
	}
}

func TestWindowsAppContainerPlanClaimsRealIsolation(t *testing.T) {
	requireAppContainer(t)
	exe := windowsCmdExe(t)
	inside := t.TempDir()
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "exit 0"), SandboxOptions{Cwd: inside})
	if plan.Kind != SandboxAppContainer || plan.File == "" {
		t.Fatalf("native plan must use AppContainer: %+v", plan)
	}
	if !plan.WriteIsolated() || !plan.HasRealIsolation() {
		t.Fatalf("AppContainer must report real read/write isolation: %+v", plan)
	}
	if plan.Network {
		t.Fatalf("network must default to off: %+v", plan)
	}
	if label := plan.Label(); label != "appcontainer+net-off" {
		t.Fatalf("plan label=%q, want appcontainer+net-off", label)
	}
	for _, want := range []string{"%USERPROFILE%", "网络默认关闭", "internetClient"} {
		if !strings.Contains(plan.Note, want) {
			t.Fatalf("plan note must describe %s: %q", want, plan.Note)
		}
	}
}

func TestWindowsAppContainerNetworkAllowedPlan(t *testing.T) {
	requireAppContainer(t)
	exe := windowsCmdExe(t)
	inside := t.TempDir()
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "exit 0"),
		SandboxOptions{Cwd: inside, Network: true, EgressAllow: []string{"example.com:443"}})
	if plan.Kind != SandboxAppContainer {
		t.Skipf("AppContainer unavailable on this host: %+v", plan)
	}
	if !plan.Network || !plan.EgressProxy {
		t.Fatalf("network+allowlist must enable the proxy path: %+v", plan)
	}
	if !strings.Contains(plan.Note, "建议性") {
		t.Fatalf("proxy note must state that the allowlist is advisory: %q", plan.Note)
	}
	if !strings.Contains(plan.Note, "LoopbackExempt") {
		t.Fatalf("proxy note must state the loopback-exemption requirement: %q", plan.Note)
	}
	if label := plan.Label(); !strings.Contains(label, "proxy") {
		t.Fatalf("plan label must list the proxy layer: %q", label)
	}
}

func TestWindowsAppContainerAllowlistWithoutNetworkStaysOff(t *testing.T) {
	requireAppContainer(t)
	exe := windowsCmdExe(t)
	plan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "exit 0"),
		SandboxOptions{Cwd: t.TempDir(), EgressAllow: []string{"example.com:443"}})
	if plan.Kind != SandboxAppContainer {
		t.Skipf("AppContainer unavailable: %s", plan.Kind)
	}
	if plan.Network || plan.EgressProxy {
		t.Fatalf("an allowlist without network permission must stay fully offline: %+v", plan)
	}
	if label := plan.Label(); label != "appcontainer+net-off" {
		t.Fatalf("label=%q, want appcontainer+net-off", label)
	}
}

// windowsSpaceFreeTempDir returns an absolute temp path cmd.exe can consume
// without quotes. windows.ComposeCommandLine escapes embedded quotes as \",
// which cmd.exe parses as an invalid file name, so a quoted path would make the
// test fail with ERROR_INVALID_NAME before any ACL is evaluated.
func windowsSpaceFreeTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if strings.ContainsAny(dir, " 	") {
		t.Skipf("temp path contains whitespace; an unquoted cmd.exe probe would test quoting, not the ACL: %s", dir)
	}
	return dir
}

// requireAccessDenied asserts the failure came from the NTFS/AppContainer
// check, not from a malformed command line (cmd reports ERROR_INVALID_NAME for
// broken quoting). The output is decoded because cmd.exe emits the console
// code page (GBK on zh-CN).
func requireAccessDenied(t *testing.T, out, what string) {
	t.Helper()
	decoded := textutil.DecodeConsoleOutput([]byte(out))
	lower := strings.ToLower(decoded)
	if !strings.Contains(decoded, "拒绝访问") &&
		!strings.Contains(lower, "access is denied") &&
		!strings.Contains(lower, "access denied") {
		t.Fatalf("%s must fail with access denied, got %q (argument/quoting error?)", what, decoded)
	}
}

func TestWindowsAppContainerRunsChildWithReadWriteIsolation(t *testing.T) {
	requireAppContainer(t)
	inside := windowsSpaceFreeTempDir(t)
	outside := windowsSpaceFreeTempDir(t)
	readable := filepath.Join(inside, "readable.txt")
	if err := os.WriteFile(readable, []byte("inside-ok"), 0o600); err != nil {
		t.Skipf("cannot create inside fixture: %v", err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top-secret"), 0o600); err != nil {
		t.Skipf("cannot create outside fixture: %v", err)
	}
	exe := windowsCmdExe(t)

	// Positive control: the same absolute-path `type` shape must read a file
	// inside the workspace. Without it, a malformed cmd line would be
	// indistinguishable from an access denial.
	controlPlan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "type "+readable), SandboxOptions{Cwd: inside})
	if controlPlan.Kind != SandboxAppContainer {
		t.Skipf("AppContainer unavailable on this host: %s (%s)", controlPlan.Kind, controlPlan.Note)
	}
	out, err := runSandboxPlan(t, controlPlan, inside)
	t.Logf("probe: level=%s label=%q control=%q err=%v", controlPlan.Kind, controlPlan.Label(), textutil.DecodeConsoleOutput([]byte(out)), err)
	if err != nil {
		t.Fatalf("positive control: reading an absolute workspace path must succeed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "inside-ok") {
		t.Fatalf("positive control did not return the workspace content: %q", out)
	}

	insideFile := filepath.Join(inside, "inside.txt")
	tempFile := filepath.Join(inside, "temp.txt")
	insidePlan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c",
		"echo ok>"+insideFile+" && echo %TEMP%>"+tempFile), SandboxOptions{Cwd: inside})
	out, err = runSandboxPlan(t, insidePlan, inside)
	if err != nil {
		t.Fatalf("write inside cwd must succeed: %v (%s)", err, out)
	}
	data, err := os.ReadFile(insideFile)
	if err != nil || !strings.Contains(string(data), "ok") {
		t.Fatalf("inside.txt missing or wrong: %q err=%v", data, err)
	}
	tmp, err := os.ReadFile(tempFile)
	tmpPath := strings.ToLower(strings.TrimSpace(string(tmp)))
	if err != nil || (!strings.Contains(tmpPath, "forge-sbx-") && !strings.Contains(tmpPath, `\packages\mirelth.forge.sbx.`)) {
		t.Fatalf("child TMP/TEMP must point at a private container temp dir: %q err=%v", tmp, err)
	}

	readPlan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "type "+secret), SandboxOptions{Cwd: inside})
	out, err = runSandboxPlan(t, readPlan, inside)
	if err == nil {
		t.Fatalf("reading a file outside the workspace must be denied, got success: %s", out)
	}
	if strings.Contains(out, "top-secret") {
		t.Fatalf("AppContainer leaked the outside file: %s", out)
	}
	t.Logf("probe: outside read=%q err=%v", textutil.DecodeConsoleOutput([]byte(out)), err)
	requireAccessDenied(t, out, "outside read")
	if _, statErr := os.Stat(secret); statErr != nil {
		t.Fatalf("outside fixture disappeared, access denial cannot be proven: %v", statErr)
	}

	escape := filepath.Join(outside, "escaped.txt")
	writePlan := PlanSandbox(quotedArgv(exe, "/d", "/v:off", "/c", "echo nope>"+escape), SandboxOptions{Cwd: inside})
	out, err = runSandboxPlan(t, writePlan, inside)
	if err == nil {
		t.Fatalf("writing outside the workspace must be denied, got success: %s", out)
	}
	t.Logf("probe: outside write=%q err=%v", textutil.DecodeConsoleOutput([]byte(out)), err)
	requireAccessDenied(t, out, "outside write")
	if _, statErr := os.Stat(escape); statErr == nil {
		t.Fatalf("AppContainer escaped into %s", escape)
	}
}

func TestWindowsAppContainerDefaultNetworkOff(t *testing.T) {
	requireAppContainer(t)
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "curl.exe")
	if _, err := os.Stat(exe); err != nil {
		t.Skipf("curl.exe unavailable: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on loopback: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	target := "http://127.0.0.1:" + strconv.Itoa(addr.Port) + "/"

	inside := t.TempDir()
	control := PlanSandbox(quotedArgv(exe, "--version"), SandboxOptions{Cwd: inside})
	if control.Kind != SandboxAppContainer {
		t.Skipf("AppContainer unavailable: %s", control.Kind)
	}
	out, err := runSandboxPlan(t, control, inside)
	if err != nil {
		t.Fatalf("curl must start inside AppContainer: %v (%s)", err, out)
	}

	blocked := PlanSandbox(quotedArgv(exe, "-sS", "--noproxy", "*", "--max-time", "3", target), SandboxOptions{Cwd: inside})
	start := time.Now()
	out, err = runSandboxPlan(t, blocked, inside)
	if err == nil {
		t.Fatalf("network must be off without internetClient, got success in %v: %s", time.Since(start), out)
	}
	if !strings.Contains(strings.ToLower(out), "could not connect") &&
		!strings.Contains(strings.ToLower(out), "failed to connect") &&
		!strings.Contains(out, "连接") {
		t.Logf("network failure output (locale-dependent): %s", out)
	}
}

func TestWindowsAppContainerNetworkAllowlistProxy(t *testing.T) {
	requireAppContainer(t)
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "curl.exe")
	if _, err := os.Stat(exe); err != nil {
		t.Skipf("curl.exe unavailable: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on loopback: %v", err)
	}
	defer ln.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			_ = conn.Close()
		}
	}()
	inside := t.TempDir()
	target := "http://127.0.0.1:" + port + "/"
	plan := PlanSandbox(quotedArgv(exe, "-sS", "--max-time", "5", target),
		SandboxOptions{Cwd: inside, Network: true, EgressAllow: []string{"127.0.0.1:" + port}})
	if plan.Kind != SandboxAppContainer || !plan.EgressProxy {
		t.Skipf("AppContainer proxy path unavailable: %+v", plan)
	}
	out, err := runSandboxPlan(t, plan, inside)
	if err != nil {
		t.Skipf("AppContainer loopback proxy not usable on this host (privateNetwork capability/loopback policy): %v (%s)", err, out)
	}
	if !strings.Contains(out, "ok") {
		t.Fatalf("expected proxied response, got %q", out)
	}
}
