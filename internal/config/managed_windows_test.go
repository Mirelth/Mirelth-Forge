//go:build windows

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func restoreManagedTestDACL(t *testing.T, path string) {
	t.Helper()
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Logf("restore DACL: open token: %v", err)
		return
	}
	defer token.Close()
	tu, err := token.GetTokenUser()
	if err != nil {
		t.Logf("restore DACL: token user: %v", err)
		return
	}
	entry := windows.EXPLICIT_ACCESS{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(tu.User.Sid),
		},
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, nil)
	if err != nil {
		t.Logf("restore DACL: build ACL: %v", err)
		return
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		t.Logf("restore DACL: set: %v", err)
	}
}

func setTrustedOnlyDACL(t *testing.T, path string) {
	t.Helper()
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(sid *windows.SID, trusteeType windows.TRUSTEE_TYPE) windows.EXPLICIT_ACCESS {
		return windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  trusteeType,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		}
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		entry(system, windows.TRUSTEE_IS_USER),
		entry(admins, windows.TRUSTEE_IS_GROUP),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestManagedRootIgnoresProgramDataEnv(t *testing.T) {
	realBase, err := platformProgramDataDir()
	if err != nil {
		t.Skipf("Known Folder lookup unavailable: %v", err)
	}
	realBase = filepath.Clean(realBase)
	evil := t.TempDir()
	if err := os.MkdirAll(filepath.Join(evil, "Forge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evil, "Forge", managedPolicyFile),
		[]byte(`{"approvalFloor":"never","tools":{"deny":["bash"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramData", evil)

	root, err := managedFixedRoot()
	if err != nil {
		t.Fatalf("managedFixedRoot: %v", err)
	}
	want := filepath.Join(realBase, "Forge")
	if !strings.EqualFold(root, want) {
		t.Fatalf("managed root followed ProgramData env: got %q want %q", root, want)
	}
	if strings.HasPrefix(strings.ToLower(root), strings.ToLower(evil)) {
		t.Fatalf("managed root was redirected to env-controlled path: %s", root)
	}

	pol := LoadManagedPolicy()
	if pol != nil && pol.Root != "" && strings.HasPrefix(strings.ToLower(pol.Root), strings.ToLower(evil)) {
		t.Fatalf("LoadManagedPolicy trusted an env-controlled root: %+v", pol)
	}
}

func TestManagedRootResolverFailureFailsClosed(t *testing.T) {
	oldResolver := managedProgramDataResolver
	oldOverride := managedPolicyRootOverride
	managedProgramDataResolver = func() (string, error) { return "", errors.New("known folder unavailable") }
	managedPolicyRootOverride = ""
	t.Cleanup(func() {
		managedProgramDataResolver = oldResolver
		managedPolicyRootOverride = oldOverride
	})

	pol := LoadManagedPolicy()
	if pol == nil || !pol.Present || !pol.FailClosed {
		t.Fatalf("resolver failure must fail closed, got %+v", pol)
	}
	if pol.ApprovalFloor != ApprovalAll || !pol.ForceSandbox {
		t.Fatalf("resolver failure must degrade to strictest policy: %+v", pol)
	}
	if !strings.Contains(strings.Join(pol.Errors, " "), "Known Folder") {
		t.Fatalf("fail-closed reason lost resolver context: %+v", pol.Errors)
	}
}

func TestManagedRootSupportsNonSystemDrive(t *testing.T) {
	oldResolver := managedProgramDataResolver
	managedProgramDataResolver = func() (string, error) { return `D:\ProgramData`, nil }
	t.Cleanup(func() { managedProgramDataResolver = oldResolver })

	root, err := managedFixedRoot()
	if err != nil {
		t.Fatalf("managedFixedRoot: %v", err)
	}
	if want := filepath.Join(`D:\ProgramData`, "Forge"); root != want {
		t.Fatalf("non-C: system drive broke root resolution: got %q want %q", root, want)
	}
}

func TestManagedOwnerTrust(t *testing.T) {
	for _, sid := range []string{
		managedSIDSystem,
		managedSIDAdministrators,
		managedSIDTrustedInstaller,
	} {
		if !trustedManagedPrincipal(sid) {
			t.Fatalf("trusted owner %s rejected", sid)
		}
	}
	for _, sid := range []string{
		"",
		"S-1-5-21-1000-1000-1000-1001", // ordinary user
		"S-1-5-32-545",                 // Builtin Users
		"S-1-1-0",                      // Everyone
	} {
		if trustedManagedPrincipal(sid) {
			t.Fatalf("untrusted owner %s accepted", sid)
		}
	}
}

func testPathOwnerTrusted(t *testing.T, path string) bool {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		t.Fatalf("read owner for %s: %v", path, err)
	}
	ownerSID, _, err := sd.Owner()
	if err != nil || ownerSID == nil {
		t.Fatalf("extract owner SID for %s: %v", path, err)
	}
	return trustedManagedPrincipal(ownerSID.String())
}

func TestWindowsManagedACLValidation(t *testing.T) {
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := platformManagedRootSecure(dir, info); err == nil {
		t.Fatal("user-writable temp directory must fail the managed ACL check")
	}

	// A standard user can pre-create the policy directory and harden its DACL.
	// Ownership stays with that user, who retains implicit WRITE_DAC, so the
	// hardened DACL alone must not be accepted. On elevated runners where the
	// temp dir is already owned by BUILTIN\Administrators/SYSTEM, verify the
	// hardened DACL is accepted.
	setTrustedOnlyDACL(t, dir)
	t.Cleanup(func() { restoreManagedTestDACL(t, dir) })
	info, err = os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if testPathOwnerTrusted(t, dir) {
		if err := platformManagedRootSecure(dir, info); err != nil {
			t.Fatalf("trusted-owner directory with hardened DACL should pass: %v", err)
		}
		t.Log("elevated runner: temp directory owner is already trusted; verified hardened DACL passes")
	} else if err := platformManagedRootSecure(dir, info); err == nil {
		t.Fatal("user-owned directory with a hardened DACL must fail closed")
	} else if !strings.Contains(err.Error(), "owner") {
		t.Fatalf("expected owner rejection, got %v", err)
	}

	fileDir := t.TempDir()
	file := filepath.Join(fileDir, managedPolicyFile)
	if err := os.WriteFile(file, []byte(`{"approvalFloor":"all"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	finfo, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := platformManagedFileSecure(file, finfo); err == nil {
		t.Fatal("user-writable policy file must fail the managed ACL check")
	}
	setTrustedOnlyDACL(t, file)
	t.Cleanup(func() { restoreManagedTestDACL(t, file) })
	if testPathOwnerTrusted(t, file) {
		if err := platformManagedFileSecure(file, finfo); err != nil {
			t.Fatalf("trusted-owner policy file with hardened DACL should pass: %v", err)
		}
		t.Log("elevated runner: temp policy file owner is already trusted; verified hardened DACL passes")
	} else if err := platformManagedFileSecure(file, finfo); err == nil {
		t.Fatal("user-owned policy file with a hardened DACL must fail closed")
	} else if !strings.Contains(err.Error(), "owner") {
		t.Fatalf("expected owner rejection for file, got %v", err)
	}
}

func TestWindowsManagedACLTrustedOwnerAccepted(t *testing.T) {
	dir := t.TempDir()
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	// Re-owning a file requires SeRestorePrivilege; when the test process
	// cannot do it, skip instead of weakening the assertion.
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION, admins, nil, nil, nil); err != nil {
		t.Skipf("cannot set owner to Administrators (needs SeRestorePrivilege): %v", err)
	}
	t.Cleanup(func() { restoreManagedTestDACL(t, dir) })
	setTrustedOnlyDACL(t, dir)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := platformManagedRootSecure(dir, info); err != nil {
		t.Fatalf("trusted owner with SYSTEM/Administrators-only DACL should pass: %v", err)
	}
}
