package security

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLandlockFSMaskIsVersionGated(t *testing.T) {
	base := landlockFSMask(1)
	if base&(landlockAccessRefer|landlockAccessTruncate|landlockAccessIoctlDev) != 0 {
		t.Fatalf("ABI 1 mask must not request newer rights: %#x", base)
	}
	if base&landlockAccessWriteFile == 0 || base&landlockAccessReadDir == 0 || base&landlockAccessExecute == 0 {
		t.Fatalf("ABI 1 mask must cover the core filesystem rights: %#x", base)
	}
	if m := landlockFSMask(2); m&landlockAccessRefer == 0 {
		t.Fatalf("ABI 2 mask must include REFER: %#x", m)
	}
	if m := landlockFSMask(2); m&landlockAccessTruncate != 0 {
		t.Fatalf("ABI 2 mask must not include TRUNCATE: %#x", m)
	}
	if m := landlockFSMask(3); m&landlockAccessTruncate == 0 {
		t.Fatalf("ABI 3 mask must include TRUNCATE: %#x", m)
	}
	if m := landlockFSMask(4); m&landlockAccessIoctlDev != 0 {
		t.Fatalf("ABI 4 mask must not include IOCTL_DEV: %#x", m)
	}
	if m := landlockFSMask(5); m&landlockAccessIoctlDev == 0 {
		t.Fatalf("ABI 5 mask must include IOCTL_DEV: %#x", m)
	}
}

func TestLandlockRulesetAttrSizeAndNetMask(t *testing.T) {
	for abi := 1; abi <= 3; abi++ {
		if got := landlockRulesetAttrSize(abi); got != 8 {
			t.Fatalf("ABI %d attr size=%d, want 8", abi, got)
		}
		if got := landlockNetMask(abi); got != 0 {
			t.Fatalf("ABI %d must not mediate network, got %#x", abi, got)
		}
	}
	for _, abi := range []int{4, 5, 6} {
		if got := landlockRulesetAttrSize(abi); got != 16 {
			t.Fatalf("ABI %d attr size=%d, want 16", abi, got)
		}
		want := landlockAccessNetBindTCP | landlockAccessNetConnectTCP
		if got := landlockNetMask(abi); got != want {
			t.Fatalf("ABI %d net mask=%#x, want %#x", abi, got, want)
		}
	}
}

func TestLandlockReadRightsOnlyGrantsReadAndExecute(t *testing.T) {
	mask := landlockFSMask(6)
	read := landlockReadRights(mask)
	if read&landlockAccessWriteFile != 0 || read&landlockAccessMakeReg != 0 || read&landlockAccessRemoveFile != 0 {
		t.Fatalf("read rights must not include write rights: %#x", read)
	}
	if read&landlockAccessReadFile == 0 || read&landlockAccessReadDir == 0 || read&landlockAccessExecute == 0 {
		t.Fatalf("read rights must include read/execute: %#x", read)
	}
	if landlockWritableRights(mask) != mask {
		t.Fatal("writable roots must be granted the full handled mask")
	}
}

func TestLandlockClassifyChild(t *testing.T) {
	denyDirs := []string{"/home/u/.ssh", "/home/u/.aws"}
	denyFiles := []string{"/home/u/.netrc", "/root/.git-credentials"}
	cases := []struct {
		child      string
		wantAllow  bool
		wantDescen bool
	}{
		{"/home/u/.ssh", false, false},
		{"/home/u/.netrc", false, false},
		{"/home", false, true},
		{"/home/u", false, true},
		{"/root", false, true},
		{"/etc", true, false},
		{"/home/u/project", true, false},
		{"/home/u2", true, false},
		{"/root2", true, false},
	}
	for _, tc := range cases {
		allow, descend := landlockClassifyChild(tc.child, denyDirs, denyFiles)
		if allow != tc.wantAllow || descend != tc.wantDescen {
			t.Errorf("%s: allow=%v descend=%v, want allow=%v descend=%v", tc.child, allow, descend, tc.wantAllow, tc.wantDescen)
		}
	}
}

type fakeDirEntry struct {
	name string
	dir  bool
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return e.dir }
func (e fakeDirEntry) Type() fs.FileMode          { return e.mode() }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }
func (e fakeDirEntry) mode() fs.FileMode {
	if e.dir {
		return fs.ModeDir
	}
	return 0
}

func TestLandlockAllowlistSkipsSensitiveSubtrees(t *testing.T) {
	p := filepath.FromSlash
	tree := map[string][]fakeDirEntry{
		p("/"):            {{name: "etc", dir: true}, {name: "home", dir: true}, {name: "opt", dir: true}},
		p("/home"):        {{name: "u", dir: true}},
		p("/home/u"):      {{name: ".ssh", dir: true}, {name: ".netrc"}, {name: "project", dir: true}},
		p("/home/u/.ssh"): {},
		p("/opt"):         {},
		p("/etc"):         {{name: "hosts"}},
	}
	readDir := func(p string) ([]fs.DirEntry, error) {
		entries, ok := tree[p]
		if !ok {
			return nil, fs.ErrNotExist
		}
		out := make([]fs.DirEntry, len(entries))
		for i, e := range entries {
			out[i] = e
		}
		return out, nil
	}
	dirs, files := landlockAllowlist(p("/"), []string{p("/home/u/.ssh")}, []string{p("/home/u/.netrc")}, readDir)
	wantDirs := []string{p("/etc"), p("/home/u/project"), p("/opt")}
	if !reflect.DeepEqual(dirs, wantDirs) {
		t.Fatalf("dirs=%v, want %v", dirs, wantDirs)
	}
	if len(files) != 0 {
		t.Fatalf("files=%v, want none", files)
	}
	for _, p := range append(append([]string{}, dirs...), files...) {
		if strings.HasPrefix(p, filepath.FromSlash("/home/u/.ssh")) || p == filepath.FromSlash("/home/u/.netrc") {
			t.Fatalf("denied path leaked into the allowlist: %s", p)
		}
	}
}

func TestSandboxWritablePathsDedup(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	extra := filepath.Join(root, "extra")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	got := sandboxWritablePaths(SandboxOptions{Cwd: cwd, ExtraWritable: []string{cwd, extra, "  "}}, false, true)
	if len(got) != 3 {
		t.Fatalf("paths=%v, want cwd + temp + extra", got)
	}
	if got[0] != cwd {
		t.Fatalf("cwd must come first: %v", got)
	}
	if got[1] != extra || got[2] != filepath.Clean(os.TempDir()) {
		t.Fatalf("extra writable dir and temp must follow cwd: %v", got)
	}
}

func TestParsePosixSingleQuotedArgv(t *testing.T) {
	cases := []struct {
		input string
		want  []string
		ok    bool
	}{
		{"'a' 'b c'", []string{"a", "b c"}, true},
		{"'it'\\''s'", nil, false},
		{"'a b'  'c'", []string{"a b", "c"}, true},
		{"echo hi", nil, false},
		{"'a' b", nil, false},
		{"'unterminated", nil, false},
		{"", nil, false},
	}
	for _, tc := range cases {
		got, ok := ParsePosixSingleQuotedArgv(tc.input)
		if ok != tc.ok || (ok && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%q: got %v ok=%v, want %v ok=%v", tc.input, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSandboxExecSpecRoundTrip(t *testing.T) {
	spec := sandboxExecSpec{
		Kind:      string(SandboxLandlock),
		Argv:      []string{"/bin/sh", "-c", "echo ok"},
		Writable:  []string{"/work"},
		DenyDirs:  []string{"/home/u/.ssh"},
		DenyFiles: []string{"/home/u/.netrc"},
		Network:   false,
	}
	encoded, err := encodeSandboxExecSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeSandboxExecSpec(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*decoded, spec) {
		t.Fatalf("round trip mismatch: %+v vs %+v", *decoded, spec)
	}
	if _, err := decodeSandboxExecSpec("not-base64!"); err == nil {
		t.Fatal("expected malformed spec to fail")
	}
	emptySpec, _ := encodeSandboxExecSpec(sandboxExecSpec{Kind: string(SandboxLandlock)})
	if _, err := decodeSandboxExecSpec(emptySpec); err == nil {
		t.Fatal("expected spec without argv to fail")
	}
}

func TestLandlockSpecShape(t *testing.T) {
	cwd := t.TempDir()
	spec := landlockSpec("echo hi", SandboxOptions{Cwd: cwd, Network: false}, 4)
	wantArgv := []string{"/bin/sh", "-c", "echo hi"}
	if !reflect.DeepEqual(spec.Argv, wantArgv) {
		t.Fatalf("argv=%v, want %v", spec.Argv, wantArgv)
	}
	if len(spec.Writable) == 0 || spec.Writable[0] != cwd {
		t.Fatalf("cwd must be the first writable root: %v", spec.Writable)
	}
	if spec.Network {
		t.Fatal("spec must deny network when options do not allow it")
	}
	note := landlockPlanNote(SandboxOptions{}, 3)
	if !strings.Contains(note, "无法隔离") {
		t.Fatalf("ABI 3 note must state the network caveat: %q", note)
	}
	note = landlockPlanNote(SandboxOptions{}, 4)
	if !strings.Contains(note, "禁止 TCP") || !strings.Contains(note, "UDP") {
		t.Fatalf("ABI 4 note must state the TCP-only boundary: %q", note)
	}
	if strings.Contains(note, "网络=禁止）") {
		t.Fatalf("ABI 4 note must not claim full network isolation: %q", note)
	}
}

func TestLandlockAllowlistResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	denied := filepath.Join(root, "denied")
	link := filepath.Join(root, "link")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(denied, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(denied, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	deniedInfo, err := os.Stat(denied)
	if err != nil {
		t.Fatal(err)
	}
	dirs, files := landlockAllowlist(root, []string{denied}, nil, os.ReadDir)
	for _, p := range append(append([]string{}, dirs...), files...) {
		if info, statErr := os.Stat(p); statErr == nil && os.SameFile(info, deniedInfo) {
			t.Fatalf("denied target leaked into the allowlist via %s", p)
		}
	}
	foundAllowed := false
	for _, d := range dirs {
		if d == allowed {
			foundAllowed = true
		}
	}
	if !foundAllowed {
		t.Fatalf("allowed directory missing from allowlist: %v", dirs)
	}
}

func TestLandlockApprovalFree(t *testing.T) {
	cases := []struct {
		abi     int
		network bool
		want    bool
	}{
		{0, false, false},
		{1, false, false},
		{3, false, false},
		{4, false, false},  // TCP only: UDP stays open
		{10, false, false}, // no Landlock UDP right is implemented
		{0, true, false},
		{1, true, true},
		{4, true, true},
		{10, true, true},
	}
	for _, tc := range cases {
		if got := landlockApprovalFree(tc.abi, tc.network); got != tc.want {
			t.Errorf("abi=%d network=%v: %v, want %v", tc.abi, tc.network, got, tc.want)
		}
	}
}
