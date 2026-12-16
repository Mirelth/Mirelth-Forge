package security

import (
	"os"
	"strings"
	"testing"
	"time"
)

func fakeProbe(goos string, files map[string]string, existing ...string) containerProbe {
	exists := map[string]bool{}
	for _, p := range existing {
		exists[p] = true
	}
	for p := range files {
		exists[p] = true
	}
	return containerProbe{
		GOOS: goos,
		Stat: func(name string) (os.FileInfo, error) {
			if exists[name] {
				return fakeFileInfo{name: name}, nil
			}
			return nil, os.ErrNotExist
		},
		ReadFile: func(name string) ([]byte, error) {
			if v, ok := files[name]; ok {
				return []byte(v), nil
			}
			return nil, os.ErrNotExist
		},
	}
}

type fakeFileInfo struct{ name string }

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func TestDetectContainerMarkers(t *testing.T) {
	cases := []struct {
		name         string
		goos         string
		files        map[string]string
		existing     []string
		wantIn       bool
		wantRuntime  ContainerRuntime
		wantEvidence string
	}{
		{
			name:         "docker env file",
			goos:         "linux",
			existing:     []string{"/.dockerenv"},
			wantIn:       true,
			wantRuntime:  ContainerDocker,
			wantEvidence: "/.dockerenv",
		},
		{
			name:         "podman containerenv file",
			goos:         "linux",
			existing:     []string{"/run/.containerenv"},
			wantIn:       true,
			wantRuntime:  ContainerPodman,
			wantEvidence: "/run/.containerenv",
		},
		{
			name:        "docker cgroup",
			goos:        "linux",
			files:       map[string]string{"/proc/1/cgroup": "12:memory:/docker/abc123\n"},
			wantIn:      true,
			wantRuntime: ContainerDocker,
		},
		{
			name:        "kubernetes cgroup",
			goos:        "linux",
			files:       map[string]string{"/proc/1/cgroup": "0::/kubepods.slice/kubepods-burstable.slice\n"},
			wantIn:      true,
			wantRuntime: ContainerKubernetes,
		},
		{
			name:        "podman libpod cgroup",
			goos:        "linux",
			files:       map[string]string{"/proc/1/cgroup": "0::/machine.slice/libpod-conmon.scope\n"},
			wantIn:      true,
			wantRuntime: ContainerPodman,
		},
		{
			name:        "lxc cgroup",
			goos:        "linux",
			files:       map[string]string{"/proc/1/cgroup": "3:cpu:/lxc/forge\n"},
			wantIn:      true,
			wantRuntime: ContainerLXC,
		},
		{
			name:        "proc1 environ container marker",
			goos:        "linux",
			files:       map[string]string{"/proc/1/environ": "PATH=/usr/bin\x00container=docker\x00"},
			wantIn:      true,
			wantRuntime: ContainerDocker,
		},
		{
			name:   "plain linux host",
			goos:   "linux",
			files:  map[string]string{"/proc/1/cgroup": "0::/init.scope\n"},
			wantIn: false,
		},
		{
			name:        "windows ignores markers",
			goos:        "windows",
			existing:    []string{"/.dockerenv", "/run/.containerenv"},
			files:       map[string]string{"/proc/1/cgroup": "/docker/abc\n"},
			wantIn:      false,
			wantRuntime: ContainerNone,
		},
		{
			name:        "darwin ignores markers",
			goos:        "darwin",
			existing:    []string{"/.dockerenv"},
			files:       map[string]string{"/proc/1/cgroup": "/docker/abc\n"},
			wantIn:      false,
			wantRuntime: ContainerNone,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := detectContainer(fakeProbe(tc.goos, tc.files, tc.existing...))
			if info.InContainer != tc.wantIn {
				t.Fatalf("InContainer = %v, want %v (info=%+v)", info.InContainer, tc.wantIn, info)
			}
			if info.Runtime != tc.wantRuntime {
				t.Fatalf("Runtime = %q, want %q", info.Runtime, tc.wantRuntime)
			}
			if tc.wantEvidence != "" && info.Evidence != tc.wantEvidence {
				t.Fatalf("Evidence = %q, want %q", info.Evidence, tc.wantEvidence)
			}
		})
	}
}

func TestContainerSandboxAdvisory(t *testing.T) {
	if got := ContainerSandboxAdvisory(ContainerInfo{}); got != "" {
		t.Fatalf("advisory for host should be empty, got %q", got)
	}
	info := ContainerInfo{InContainer: true, Runtime: ContainerDocker, Evidence: "/.dockerenv"}
	msg := ContainerSandboxAdvisory(info)
	for _, want := range []string{"Docker", "/.dockerenv", "--no-sandbox", "FORGE_SANDBOX=0", "sandbox:false", "managed policy"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("advisory missing %q: %s", want, msg)
		}
	}
}

func TestDetectContainerRealHostDoesNotPanic(t *testing.T) {
	info := DetectContainer()
	if !info.InContainer && info.Runtime != ContainerNone {
		t.Fatalf("inconsistent host probe: %+v", info)
	}
	if got := IsContainerEnvironment(); got != info.InContainer {
		t.Fatalf("IsContainerEnvironment = %v, DetectContainer = %v", got, info.InContainer)
	}
	if got := DetectContainerRuntime(); got != info.Runtime {
		t.Fatalf("DetectContainerRuntime = %q, DetectContainer = %q", got, info.Runtime)
	}
}

func TestContainerRuntimeLabel(t *testing.T) {
	cases := map[ContainerRuntime]string{
		ContainerNone:       "非容器",
		ContainerDocker:     "Docker",
		ContainerPodman:     "Podman",
		ContainerKubernetes: "Kubernetes",
		ContainerLXC:        "LXC",
		ContainerOther:      "容器",
	}
	for rt, want := range cases {
		if got := rt.Label(); got != want {
			t.Fatalf("Label(%q) = %q, want %q", rt, got, want)
		}
	}
}
