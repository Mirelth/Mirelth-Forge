package security

import (
	"fmt"
	"os"
	"runtime"
	"strings"
)

// ContainerRuntime identifies the container runtime forge is running inside.
type ContainerRuntime string

const (
	ContainerNone       ContainerRuntime = ""
	ContainerDocker     ContainerRuntime = "docker"
	ContainerPodman     ContainerRuntime = "podman"
	ContainerKubernetes ContainerRuntime = "kubernetes"
	ContainerLXC        ContainerRuntime = "lxc"
	ContainerOther      ContainerRuntime = "container"
)

// Label returns the human-readable runtime name used in advisory messages.
func (r ContainerRuntime) Label() string {
	switch r {
	case ContainerDocker:
		return "Docker"
	case ContainerPodman:
		return "Podman"
	case ContainerKubernetes:
		return "Kubernetes"
	case ContainerLXC:
		return "LXC"
	case ContainerOther:
		return "容器"
	default:
		return "非容器"
	}
}

// ContainerInfo describes what the container probe observed. Evidence names the
// marker that triggered detection (e.g. "/.dockerenv" or a cgroup entry).
type ContainerInfo struct {
	InContainer bool
	Runtime     ContainerRuntime
	Evidence    string
}

// containerProbe abstracts the host reads used for detection so tests can
// inject fixtures instead of depending on the real filesystem.
type containerProbe struct {
	GOOS     string
	Stat     func(name string) (os.FileInfo, error)
	ReadFile func(name string) ([]byte, error)
}

func defaultContainerProbe() containerProbe {
	return containerProbe{
		GOOS:     runtime.GOOS,
		Stat:     os.Stat,
		ReadFile: os.ReadFile,
	}
}

const (
	dockerEnvFile    = "/.dockerenv"
	containerenvFile = "/run/.containerenv"
	procCgroupFile   = "/proc/1/cgroup"
	proc1EnvironFile = "/proc/1/environ"
)

// detectContainer inspects the Linux container markers through the injected
// probe. Non-Linux hosts always report ContainerNone: Windows and macOS do not
// expose these markers, and probing them there is meaningless.
func detectContainer(probe containerProbe) ContainerInfo {
	if probe.GOOS != "linux" {
		return ContainerInfo{}
	}

	if probe.Stat != nil {
		if _, err := probe.Stat(dockerEnvFile); err == nil {
			return ContainerInfo{InContainer: true, Runtime: ContainerDocker, Evidence: dockerEnvFile}
		}
		if _, err := probe.Stat(containerenvFile); err == nil {
			return ContainerInfo{InContainer: true, Runtime: ContainerPodman, Evidence: containerenvFile}
		}
	}

	if probe.ReadFile != nil {
		if data, err := probe.ReadFile(procCgroupFile); err == nil {
			if rt, marker := matchCgroupContainer(string(data)); rt != ContainerNone {
				return ContainerInfo{InContainer: true, Runtime: rt, Evidence: fmt.Sprintf("%s: %s", procCgroupFile, marker)}
			}
		}
		if data, err := probe.ReadFile(proc1EnvironFile); err == nil {
			if rt, marker := matchEnvironContainer(data); rt != ContainerNone {
				return ContainerInfo{InContainer: true, Runtime: rt, Evidence: fmt.Sprintf("%s: %s", proc1EnvironFile, marker)}
			}
		}
	}

	return ContainerInfo{}
}

func matchCgroupContainer(cgroup string) (ContainerRuntime, string) {
	lower := strings.ToLower(cgroup)
	markers := []struct {
		needle string
		rt     ContainerRuntime
	}{
		{"kubepods", ContainerKubernetes},
		{"libpod", ContainerPodman},
		{"podman", ContainerPodman},
		{"docker", ContainerDocker},
		{"containerd", ContainerDocker},
		{"crio", ContainerPodman},
		{"lxc", ContainerLXC},
	}
	for _, m := range markers {
		if strings.Contains(lower, m.needle) {
			return m.rt, m.needle
		}
	}
	return ContainerNone, ""
}

func matchEnvironContainer(environ []byte) (ContainerRuntime, string) {
	for _, entry := range strings.Split(string(environ), "\x00") {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if key == "container" {
			v := strings.ToLower(strings.TrimSpace(value))
			if v == "" {
				continue
			}
			switch v {
			case "docker", "containerd":
				return ContainerDocker, "container=" + value
			case "kubepods":
				return ContainerKubernetes, "container=" + value
			case "podman", "libpod":
				return ContainerPodman, "container=" + value
			case "lxc":
				return ContainerLXC, "container=" + value
			default:
				return ContainerOther, "container=" + value
			}
		}
	}
	return ContainerNone, ""
}

// DetectContainer probes the current process for Linux container isolation
// markers (/.dockerenv, /run/.containerenv, /proc/1/cgroup, /proc/1/environ).
// It always reports no container on Windows and other non-Linux platforms.
func DetectContainer() ContainerInfo {
	return detectContainer(defaultContainerProbe())
}

// IsContainerEnvironment reports whether forge is running inside a container.
func IsContainerEnvironment() bool {
	return DetectContainer().InContainer
}

// ContainerRuntime returns the detected container runtime, or ContainerNone
// when forge is not running inside a container.
func DetectContainerRuntime() ContainerRuntime {
	return DetectContainer().Runtime
}

// ContainerSandboxAdvisory renders the one-time stderr warning shown when the
// sandbox is active inside a container. It names every supported way to opt out
// (--no-sandbox, FORGE_SANDBOX=0, config.json sandbox:false).
func ContainerSandboxAdvisory(info ContainerInfo) string {
	if !info.InContainer {
		return ""
	}
	evidence := info.Evidence
	if evidence == "" {
		evidence = "未知标记"
	}
	return fmt.Sprintf(
		"检测到 Forge 正在容器环境中运行（%s，证据：%s）。当前已启用文件系统沙箱（Landlock/bwrap），容器内的系统路径（如 /var/lib/apt）可能被限制为只读。"+
			"若外层容器已提供隔离，可显式关闭内层沙箱：使用 --no-sandbox、设置环境变量 FORGE_SANDBOX=0，或在 config.json 中设置 sandbox:false；"+
			"若 managed policy 强制沙箱（ForceSandbox/FailClosed），沙箱仍会保持开启。",
		info.Runtime.Label(), evidence,
	)
}
