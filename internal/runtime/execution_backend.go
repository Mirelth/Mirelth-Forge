package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ExecutionRequest describes one isolated command invocation on an execution
// backend (local host, Docker container, or remote Daytona-style sandbox).
type ExecutionRequest struct {
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	Shell     bool              `json:"shell,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Stdin     string            `json:"stdin,omitempty"`
	Timeout   time.Duration     `json:"timeout,omitempty"`
	Image     string            `json:"image,omitempty"`
	Workspace string            `json:"workspace,omitempty"`
}

// ExecutionResult captures stdout/stderr/exit code for one backend run.
type ExecutionResult struct {
	Backend    string `json:"backend"`
	ExitCode   int    `json:"exitCode"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

// ExecutionBackend abstracts where commands run so Harbor evaluation and the
// product runtime can share the same execution contract.
type ExecutionBackend interface {
	Name() string
	Run(ctx context.Context, req ExecutionRequest) (*ExecutionResult, error)
	Close() error
}

func execShellArgv(cmd string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/C", cmd}
	}
	return "/bin/sh", []string{"-c", cmd}
}

func normalizeExecutionRequest(req *ExecutionRequest) {
	if req.Timeout <= 0 {
		req.Timeout = 120 * time.Second
	}
	if strings.TrimSpace(req.Workspace) == "" {
		if req.Cwd != "" {
			req.Workspace = req.Cwd
		} else {
			req.Workspace, _ = os.Getwd()
		}
	}
}

// LocalExecutionBackend runs commands directly on the current host.
type LocalExecutionBackend struct{}

func (LocalExecutionBackend) Name() string { return "local" }
func (LocalExecutionBackend) Close() error { return nil }

func (LocalExecutionBackend) Run(ctx context.Context, req ExecutionRequest) (*ExecutionResult, error) {
	normalizeExecutionRequest(&req)
	runCtx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	var exe string
	var args []string
	if req.Shell {
		exe, args = execShellArgv(req.Command)
	} else {
		exe = req.Command
		args = append(args, req.Args...)
	}
	if strings.TrimSpace(exe) == "" {
		return nil, fmt.Errorf("execution backend: command is required")
	}
	cmd := exec.CommandContext(runCtx, exe, args...)
	if req.Cwd != "" {
		cmd.Dir = req.Cwd
	}
	env := os.Environ()
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	start := time.Now()
	err := cmd.Run()
	res := &ExecutionResult{Backend: "local", Stdout: out.String(), Stderr: errBuf.String(), DurationMs: time.Since(start).Milliseconds()}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		if runCtx.Err() == context.DeadlineExceeded {
			res.ExitCode = 124
			res.Stderr += "\n[timed out]"
			return res, nil
		}
		return res, err
	}
	return res, nil
}

// DockerExecutionBackend executes commands inside a throwaway Docker container
// with the workspace mounted at /workspace.
type DockerExecutionBackend struct {
	Image   string
	Docker  string
	Network string
}

func (b *DockerExecutionBackend) Name() string { return "docker" }
func (b *DockerExecutionBackend) Close() error { return nil }

func (b *DockerExecutionBackend) Run(ctx context.Context, req ExecutionRequest) (*ExecutionResult, error) {
	normalizeExecutionRequest(&req)
	image := strings.TrimSpace(req.Image)
	if image == "" {
		image = strings.TrimSpace(b.Image)
	}
	if image == "" {
		return nil, fmt.Errorf("docker backend: image is required")
	}
	dockerBin := strings.TrimSpace(b.Docker)
	if dockerBin == "" {
		dockerBin = "docker"
	}
	args := []string{"run", "--rm", "-v", req.Workspace + ":/workspace", "-w", "/workspace"}
	network := strings.TrimSpace(b.Network)
	if network == "" {
		network = "none"
	}
	args = append(args, "--network", network)
	for k, v := range req.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, image)
	if req.Shell {
		exe, shellArgs := execShellArgv(req.Command)
		// Inside Linux containers always use /bin/sh regardless of host OS.
		exe, shellArgs = "/bin/sh", []string{"-c", req.Command}
		args = append(args, exe)
		args = append(args, shellArgs...)
	} else {
		args = append(args, req.Command)
		args = append(args, req.Args...)
	}
	local := LocalExecutionBackend{}
	localReq := req
	localReq.Shell = false
	localReq.Command = dockerBin
	localReq.Args = args
	res, err := local.Run(ctx, localReq)
	if res != nil {
		res.Backend = "docker"
	}
	return res, err
}

// HTTPExecutionBackend talks to a remote execution service (for example a
// Daytona-style sandbox) over a simple JSON HTTP contract:
//
//	POST <Endpoint>/run  body: ExecutionRequest  response: ExecutionResult
type HTTPExecutionBackend struct {
	BackendName string
	Endpoint    string
	APIKey      string
	Client      *http.Client
}

func (b *HTTPExecutionBackend) Name() string {
	if strings.TrimSpace(b.BackendName) == "" {
		return "remote"
	}
	return b.BackendName
}
func (b *HTTPExecutionBackend) Close() error { return nil }

func (b *HTTPExecutionBackend) Run(ctx context.Context, req ExecutionRequest) (*ExecutionResult, error) {
	normalizeExecutionRequest(&req)
	endpoint := strings.TrimRight(strings.TrimSpace(b.Endpoint), "/")
	if endpoint == "" {
		return nil, fmt.Errorf("%s backend: endpoint is required", b.Name())
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/run", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(b.APIKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: req.Timeout + 10*time.Second}
	}
	start := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%s backend request failed: %w", b.Name(), err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s backend HTTP %d: %s", b.Name(), resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res ExecutionResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("%s backend response parse: %w", b.Name(), err)
	}
	if res.Backend == "" {
		res.Backend = b.Name()
	}
	if res.DurationMs == 0 {
		res.DurationMs = time.Since(start).Milliseconds()
	}
	return &res, nil
}

// ResolveExecutionBackend builds a backend from environment configuration:
// FORGE_EXEC_BACKEND=local|docker|daytona and matching URL/image env vars.
func ResolveExecutionBackend() (ExecutionBackend, error) {
	name := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_EXEC_BACKEND")))
	if name == "" {
		name = "local"
	}
	switch name {
	case "local":
		return LocalExecutionBackend{}, nil
	case "docker":
		image := strings.TrimSpace(os.Getenv("FORGE_DOCKER_IMAGE"))
		if image == "" {
			image = "golang:1.22"
		}
		return &DockerExecutionBackend{Image: image, Network: strings.TrimSpace(os.Getenv("FORGE_DOCKER_NETWORK"))}, nil
	case "daytona", "remote":
		endpoint := strings.TrimSpace(os.Getenv("FORGE_DAYTONA_URL"))
		if endpoint == "" {
			endpoint = strings.TrimSpace(os.Getenv("FORGE_EXEC_BACKEND_URL"))
		}
		if endpoint == "" {
			return nil, fmt.Errorf("FORGE_EXEC_BACKEND=%s 需要 FORGE_DAYTONA_URL 或 FORGE_EXEC_BACKEND_URL", name)
		}
		return &HTTPExecutionBackend{BackendName: name, Endpoint: endpoint, APIKey: os.Getenv("FORGE_DAYTONA_API_KEY")}, nil
	default:
		return nil, fmt.Errorf("未知 FORGE_EXEC_BACKEND: %s（支持 local / docker / daytona）", name)
	}
}
