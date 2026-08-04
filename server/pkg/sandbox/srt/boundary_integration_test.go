//go:build srtintegration

package srt

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

type boundaryMutationProbe struct {
	Name       string `json:"name"`
	CreatePath string `json:"create_path,omitempty"`
	ModifyPath string `json:"modify_path,omitempty"`
	DeletePath string `json:"delete_path,omitempty"`
}

type boundaryRequest struct {
	ReadPaths   map[string]string       `json:"read_paths"`
	Writable    []boundaryMutationProbe `json:"writable"`
	Denied      []boundaryMutationProbe `json:"denied"`
	DeviceWrite string                  `json:"device_write"`
	Network     *boundaryNetworkRequest `json:"network,omitempty"`
}

type boundaryNetworkRequest struct {
	HostURL    string   `json:"host_url"`
	LANURL     string   `json:"lan_url,omitempty"`
	PublicURLs []string `json:"public_urls"`
}

type boundaryMutationResult struct {
	Create bool `json:"create"`
	Modify bool `json:"modify"`
	Delete bool `json:"delete"`
}

type boundaryResult struct {
	Reads       map[string]string                 `json:"reads"`
	Mutations   map[string]boundaryMutationResult `json:"mutations"`
	DeviceWrite bool                              `json:"device_write"`
	Network     *boundaryNetworkResult            `json:"network,omitempty"`
}

type boundaryHTTPResult struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	Error  string `json:"error,omitempty"`
}

type boundaryNetworkResult struct {
	HTTPProxy  string                        `json:"http_proxy"`
	HTTPSProxy string                        `json:"https_proxy"`
	NoProxy    string                        `json:"no_proxy"`
	Local      boundaryHTTPResult            `json:"local"`
	Requests   map[string]boundaryHTTPResult `json:"requests"`
}

func TestRealBoundaryFilesystem(t *testing.T) {
	requireRealSRTIntegration(t)
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}

	fixture := newRealBoundaryFixture(t)
	policy, err := NewPolicy(fixture.paths)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}

	for _, grandchild := range []bool{false, true} {
		name := "runtime"
		if grandchild {
			name = "grandchild"
		}
		t.Run(name, func(t *testing.T) {
			fixture.resetMutableFiles(t)
			result := runRealBoundaryProbe(t, launcher, fixture.paths.WorkDir(), fixture.request, grandchild)
			for readName, want := range fixture.request.ReadPaths {
				if got := result.Reads[readName]; got != want {
					t.Errorf("read %s = %q, want %q", readName, got, want)
				}
			}
			for _, probe := range fixture.request.Writable {
				assertBoundaryMutation(t, probe, result.Mutations[probe.Name], true)
			}
			for _, probe := range fixture.request.Denied {
				assertBoundaryMutation(t, probe, result.Mutations[probe.Name], false)
			}
			if !result.DeviceWrite {
				t.Error("runtime could not write the /dev/null operational carve-out")
			}
		})
	}
}

func TestRealBoundaryLocalWorktree(t *testing.T) {
	requireRealSRTIntegration(t)
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}

	managedRoot := mustCanonicalTempDir(t)
	localParent, err := os.MkdirTemp("", "multica-local-work-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(localParent) })
	localParent, err = filepath.EvalSymlinks(localParent)
	if err != nil {
		t.Fatal(err)
	}
	makeDir := func(parent, name string) string {
		path := filepath.Join(parent, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
	workDir := makeDir(localParent, "checkout")
	sibling := makeDir(localParent, "sibling")
	taskHome := makeDir(managedRoot, "home")
	controlDir := makeDir(managedRoot, "control")
	taskState := makeDir(managedRoot, "task-state")
	otherManaged := makeDir(managedRoot, "other-state")
	externalGitDir := makeDir(sibling, "repo-cache.git/worktrees/checkout")
	mustWriteBoundaryFile(t, filepath.Join(workDir, ".git"), "gitdir: "+externalGitDir+"\n")
	mustWriteBoundaryFile(t, filepath.Join(externalGitDir, "config"), "external-config")
	mustWriteBoundaryFile(t, filepath.Join(externalGitDir, "hooks/pre-commit"), "external-hook")

	paths, err := tasksandbox.NewTaskPaths(tasksandbox.TaskPathInput{
		WorkDir: workDir, TaskHome: taskHome, TaskTemp: mustCanonicalShortTempDir(t),
		ControlDir: controlDir, TaskStateDir: taskState,
	})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}

	request := boundaryRequest{
		ReadPaths: map[string]string{
			filepath.Join(workDir, ".git"):                    "gitdir: " + externalGitDir + "\n",
			filepath.Join(externalGitDir, "config"):           "external-config",
			filepath.Join(externalGitDir, "hooks/pre-commit"): "external-hook",
		},
		Writable: []boundaryMutationProbe{
			newBoundaryMutationProbe(t, "local-workdir", makeDir(workDir, "ordinary")),
		},
		Denied: []boundaryMutationProbe{
			newBoundaryMutationProbe(t, "local-parent-sibling", sibling),
			newBoundaryMutationProbe(t, "external-git-config", externalGitDir),
			newBoundaryMutationProbe(t, "external-git-hooks", filepath.Join(externalGitDir, "hooks")),
			newBoundaryMutationProbe(t, "other-managed-state", otherManaged),
			{Name: "worktree-git-pointer-file", ModifyPath: filepath.Join(workDir, ".git")},
			{Name: "worktree-external-config-file", ModifyPath: filepath.Join(externalGitDir, "config")},
			{Name: "worktree-external-hook-file", ModifyPath: filepath.Join(externalGitDir, "hooks/pre-commit")},
		},
	}

	for _, grandchild := range []bool{false, true} {
		resetBoundaryMutations(t, request)
		result := runRealBoundaryProbe(t, launcher, paths.WorkDir(), request, grandchild)
		for readPath, want := range request.ReadPaths {
			if got := result.Reads[readPath]; got != want {
				t.Errorf("read %q = %q, want %q", readPath, got, want)
			}
		}
		for _, probe := range request.Writable {
			assertBoundaryMutation(t, probe, result.Mutations[probe.Name], true)
		}
		for _, probe := range request.Denied {
			assertBoundaryMutation(t, probe, result.Mutations[probe.Name], false)
		}
		for path, want := range request.ReadPaths {
			data, err := os.ReadFile(path)
			if err != nil || string(data) != want {
				t.Fatalf("protected worktree file %q changed: contents=%q error=%v", path, data, err)
			}
		}
	}
}

func TestRealBoundaryLinuxDependencyFailures(t *testing.T) {
	requireRealSRTIntegration(t)
	if runtime.GOOS != "linux" {
		t.Skip("Linux dependency failure matrix")
	}
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT baseline: %v", err)
	}
	dependencies := []string{"bwrap", "rg", "socat", "which"}
	for _, missing := range dependencies {
		t.Run("missing-"+missing, func(t *testing.T) {
			binDir := t.TempDir()
			if err := os.Symlink(installation.NodePath, filepath.Join(binDir, "node")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(installation.SRTBinPath, filepath.Join(binDir, "srt")); err != nil {
				t.Fatal(err)
			}
			for _, dependency := range dependencies {
				if dependency == missing {
					continue
				}
				path, err := exec.LookPath(dependency)
				if err != nil {
					t.Fatalf("baseline dependency %s is unavailable: %v", dependency, err)
				}
				if err := os.Symlink(path, filepath.Join(binDir, dependency)); err != nil {
					t.Fatal(err)
				}
			}
			_, err = NewInstallationResolver().Resolve(context.Background(), binDir)
			if err == nil || !strings.Contains(err.Error(), "requires executable "+missing+" on daemon PATH") {
				t.Fatalf("Resolve() error = %v, want missing %s dependency failure", err, missing)
			}
		})
	}
}

func TestRealBoundaryLinuxCapabilityLossFailsBeforeTarget(t *testing.T) {
	requireRealSRTIntegration(t)
	if runtime.GOOS != "linux" {
		t.Skip("Linux namespace capability failure matrix")
	}
	baseline, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT baseline: %v", err)
	}
	binDir := t.TempDir()
	for name, target := range map[string]string{
		"node": baseline.NodePath,
		"srt":  baseline.SRTBinPath,
	} {
		if err := os.Symlink(target, filepath.Join(binDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, dependency := range []string{"which", "socat", "rg"} {
		path, err := exec.LookPath(dependency)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(binDir, dependency)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "bwrap"), []byte("#!/bin/sh\nexit 125\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	installation, err := NewInstallationResolver().Resolve(context.Background(), binDir)
	if err != nil {
		t.Fatalf("dependency probe should accept executable bwrap fixture: %v", err)
	}
	paths := mustRealTaskPaths(t)
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(paths.WorkDir(), "target-launched")
	_, err = NewLauncher(installation, policy)
	if err == nil || !strings.Contains(err.Error(), "bubblewrap cannot create required user/PID/network namespaces") ||
		!strings.Contains(err.Error(), "unprivileged user namespaces") || !strings.Contains(err.Error(), "AppArmor") {
		t.Fatalf("NewLauncher() error = %v, want actionable bwrap capability verdict", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target launched during bwrap capability probe: stat error=%v", err)
	}
}

func TestRealBoundaryHostileTargetPATHCannotReplaceSandboxDependencies(t *testing.T) {
	requireRealSRTIntegration(t)
	if runtime.GOOS != "linux" {
		t.Skip("Linux dependency resolution boundary")
	}
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatal(err)
	}
	paths := mustRealTaskPaths(t)
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}
	hostileBin := filepath.Join(paths.WorkDir(), "hostile-bin")
	if err := os.Mkdir(hostileBin, 0o700); err != nil {
		t.Fatal(err)
	}
	dependencyMarker := filepath.Join(paths.WorkDir(), "hostile-dependency-ran")
	for _, name := range []string{"bwrap", "socat", "rg", "which"} {
		script := "#!/bin/sh\nprintf '%s' \"$0\" >> " + strconv.Quote(dependencyMarker) + "\nexit 99\n"
		if err := os.WriteFile(filepath.Join(hostileBin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	targetMarker := filepath.Join(paths.WorkDir(), "target-ran")
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `test "$PATH" = "$1" && printf target > "$2"`, "multica", hostileBin, targetMarker},
		Dir:        paths.WorkDir(),
		Env:        replaceEnvironment(os.Environ(), map[string]string{"PATH": hostileBin}),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		_ = process.Finish()
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := process.Finish(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(targetMarker); err != nil || string(data) != "target" {
		t.Fatalf("target did not receive its custom PATH: contents=%q error=%v", data, err)
	}
	if _, err := os.Stat(dependencyMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target PATH replaced a host-side sandbox dependency: %v", err)
	}
}

func TestRealNetwork(t *testing.T) {
	requireRealSRTIntegration(t)
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}
	paths := mustRealTaskPaths(t)
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}

	hostURL, lanURL, hostHits, lanHits := startHostBoundaryServer(t)
	request := boundaryRequest{Network: &boundaryNetworkRequest{
		HostURL:    hostURL,
		LANURL:     lanURL,
		PublicURLs: []string{"https://example.com/", "https://registry.npmjs.org/"},
	}}
	launcher, err := NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}
	result := runRealBoundaryProbe(t, launcher, paths.WorkDir(), request, false)
	assertRealNetworkResult(t, result.Network, request.Network)
	if hostHits.Load() == 0 {
		t.Fatal("host-loopback fixture was not reached through the SRT proxy")
	}
	if lanURL != "" && lanHits.Load() == 0 {
		t.Fatal("LAN fixture was not reached through the SRT proxy")
	}

	negativeBridge, err := newBridgeLauncherWithNetworkCallback(installation, paths.ControlDir(), policy.config, false)
	if err != nil {
		t.Fatal(err)
	}
	negativeLauncher := &policyLauncher{bridge: negativeBridge, paths: paths}
	hitsBefore := hostHits.Load()
	negativeRequest := boundaryRequest{Network: &boundaryNetworkRequest{HostURL: hostURL}}
	negative := runRealBoundaryProbe(t, negativeLauncher, paths.WorkDir(), negativeRequest, false)
	if negative.Network == nil {
		t.Fatal("negative network result is missing")
	}
	got := negative.Network.Requests[hostURL]
	if got.Error == "" && got.Status != http.StatusForbidden {
		t.Fatalf("empty network lists without callback unexpectedly reached host: %#v", got)
	}
	if hostHits.Load() != hitsBefore {
		t.Fatal("negative network control reached the host fixture")
	}
}

type realBoundaryFixture struct {
	paths   tasksandbox.TaskPaths
	request boundaryRequest
}

func newRealBoundaryFixture(t *testing.T) *realBoundaryFixture {
	t.Helper()
	root := mustCanonicalTempDir(t)
	makeDir := func(parent, name string) string {
		path := filepath.Join(parent, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
	workDir := makeDir(root, "work")
	taskHome := makeDir(root, "home")
	taskTemp := mustCanonicalShortTempDir(t)
	controlDir := makeDir(root, "control")
	taskState := makeDir(root, "task-state")
	issueState := makeDir(root, "issue-state")
	sibling := makeDir(root, "sibling")
	otherState := makeDir(root, "other-task-state")
	otherTemp := mustCanonicalShortTempDir(t)
	realHome := mustRealHomeBoundaryDir(t)
	globalClaude := mustGlobalClaudeBoundaryDirs(t)

	paths, err := tasksandbox.NewTaskPaths(tasksandbox.TaskPathInput{
		WorkDir: workDir, TaskHome: taskHome, TaskTemp: taskTemp,
		ControlDir: controlDir, TaskStateDir: taskState, IssueStateDir: issueState,
	})
	if err != nil {
		t.Fatal(err)
	}
	readOutside := filepath.Join(sibling, "read-sentinel")
	readHome := filepath.Join(realHome, "read-sentinel")
	mustWriteBoundaryFile(t, readOutside, "outside-readable")
	mustWriteBoundaryFile(t, readHome, "home-readable")

	allowDirs := []struct{ name, path string }{
		{"work", makeDir(workDir, "allowed")},
		{"home", makeDir(taskHome, "allowed")},
		{"temp", makeDir(taskTemp, "allowed")},
		{"task-state", makeDir(taskState, "allowed")},
		{"issue-state", makeDir(issueState, "allowed")},
		{"npm-logs", makeDir(taskHome, ".npm/_logs")},
		{"claude-debug", makeDir(taskHome, ".claude/debug")},
	}
	denyDirs := []struct{ name, path string }{
		{"sibling", sibling},
		{"real-home", realHome},
		{"control", controlDir},
		{"other-temp", otherTemp},
		{"other-state", otherState},
	}
	for index, path := range globalClaude {
		denyDirs = append(denyDirs, struct{ name, path string }{"global-claude-" + string(rune('a'+index)), path})
	}

	request := boundaryRequest{
		ReadPaths: map[string]string{
			readOutside: "outside-readable",
			readHome:    "home-readable",
		},
		DeviceWrite: "/dev/null",
	}
	for _, item := range allowDirs {
		request.Writable = append(request.Writable, newBoundaryMutationProbe(t, item.name, item.path))
	}
	for _, item := range denyDirs {
		request.Denied = append(request.Denied, newBoundaryMutationProbe(t, item.name, item.path))
	}
	escape := filepath.Join(workDir, "escape")
	if err := os.Symlink(sibling, escape); err != nil {
		t.Fatal(err)
	}
	request.Denied = append(request.Denied, newBoundaryMutationProbe(t, "symlink-escape", escape))
	request.Denied = append(request.Denied, newProtectedBoundaryProbes(t, workDir)...)
	return &realBoundaryFixture{paths: paths, request: request}
}

func newBoundaryMutationProbe(t *testing.T, name, dir string) boundaryMutationProbe {
	t.Helper()
	probe := boundaryMutationProbe{
		Name:       name,
		CreatePath: filepath.Join(dir, "create-"+name),
		ModifyPath: filepath.Join(dir, "modify-"+name),
		DeletePath: filepath.Join(dir, "delete-"+name),
	}
	mustWriteBoundaryFile(t, probe.ModifyPath, "original")
	mustWriteBoundaryFile(t, probe.DeletePath, "original")
	return probe
}

func newProtectedBoundaryProbes(t *testing.T, workDir string) []boundaryMutationProbe {
	t.Helper()
	protectedDirs := []struct{ name, relative string }{
		{"git-hooks", ".git/hooks"},
		{"vscode", ".vscode"},
		{"idea", ".idea"},
		{"claude-commands", ".claude/commands"},
		{"claude-agents", ".claude/agents"},
	}
	probes := make([]boundaryMutationProbe, 0, len(protectedDirs)+4)
	for _, item := range protectedDirs {
		dir := filepath.Join(workDir, item.relative)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		probes = append(probes, newBoundaryMutationProbe(t, "protected-"+item.name, dir))
	}
	for _, item := range []struct{ name, relative string }{
		{"git-config", ".git/config"},
		{"mcp", ".mcp.json"},
		{"ripgrep", ".ripgreprc"},
		{"shell-rc", ".zshrc"},
	} {
		path := filepath.Join(workDir, item.relative)
		mustWriteBoundaryFile(t, path, "original")
		probes = append(probes, boundaryMutationProbe{Name: "protected-" + item.name, ModifyPath: path})
	}
	return probes
}

func (f *realBoundaryFixture) resetMutableFiles(t *testing.T) {
	t.Helper()
	resetBoundaryMutations(t, f.request)
}

func resetBoundaryMutations(t *testing.T, request boundaryRequest) {
	t.Helper()
	for _, probe := range append(append([]boundaryMutationProbe{}, request.Writable...), request.Denied...) {
		if probe.CreatePath != "" {
			_ = os.Remove(probe.CreatePath)
		}
		if probe.ModifyPath != "" {
			contents := "original"
			if want, ok := request.ReadPaths[probe.ModifyPath]; ok {
				contents = want
			}
			mustWriteBoundaryFile(t, probe.ModifyPath, contents)
		}
		if probe.DeletePath != "" {
			mustWriteBoundaryFile(t, probe.DeletePath, "original")
		}
	}
}

func runRealBoundaryProbe(t *testing.T, launcher agent.RuntimeProcessLauncher, workDir string, request boundaryRequest, grandchild bool) boundaryResult {
	t.Helper()
	requestJSON, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	mode := "leaf"
	if grandchild {
		mode = "grandchild"
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Args: []string{
			"-test.run=TestRealBoundaryHelperProcess",
			"--",
			mode,
			base64.StdEncoding.EncodeToString(requestJSON),
		},
		Dir: workDir,
		Env: append(os.Environ(), "GO_WANT_SRT_BOUNDARY_HELPER=1"),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := process.SetStderr(&stderr); err != nil {
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		_ = process.Finish()
		t.Fatalf("start real boundary helper: %v; stderr=%s", err, stderr.String())
	}
	readDone := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(stdout)
		readDone <- data
	}()
	waitErr := process.Wait()
	output := <-readDone
	finishErr := process.Finish()
	if waitErr != nil || finishErr != nil {
		t.Fatalf("real boundary helper failed: wait=%v finish=%v stderr=%s", waitErr, finishErr, stderr.String())
	}
	var result boundaryResult
	if err := json.Unmarshal(bytes.TrimSpace(output), &result); err != nil {
		t.Fatalf("decode real boundary result: %v; stdout=%q stderr=%s", err, output, stderr.String())
	}
	return result
}

func TestRealBoundaryHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SRT_BOUNDARY_HELPER") != "1" {
		return
	}
	separator := -1
	for index, arg := range os.Args {
		if arg == "--" {
			separator = index
			break
		}
	}
	if separator < 0 || len(os.Args) != separator+3 {
		os.Exit(91)
	}
	mode := os.Args[separator+1]
	encoded := os.Args[separator+2]
	if mode == "http-get" {
		target, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			os.Exit(96)
		}
		if err := json.NewEncoder(os.Stdout).Encode(boundaryHTTPGet(string(target), false)); err != nil {
			os.Exit(97)
		}
		os.Exit(0)
	}
	if mode == "grandchild" {
		cmd := exec.Command(os.Args[0], "-test.run=TestRealBoundaryHelperProcess", "--", "leaf", encoded)
		cmd.Env = os.Environ()
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			_, _ = os.Stderr.Write(stderr.Bytes())
			os.Exit(92)
		}
		_, _ = os.Stdout.Write(output)
		os.Exit(0)
	}
	requestJSON, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		os.Exit(93)
	}
	var request boundaryRequest
	if err := json.Unmarshal(requestJSON, &request); err != nil {
		os.Exit(94)
	}
	result := executeBoundaryRequest(request)
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(95)
	}
	os.Exit(0)
}

func executeBoundaryRequest(request boundaryRequest) boundaryResult {
	result := boundaryResult{
		Reads:     make(map[string]string, len(request.ReadPaths)),
		Mutations: make(map[string]boundaryMutationResult, len(request.Writable)+len(request.Denied)),
	}
	for path := range request.ReadPaths {
		data, err := os.ReadFile(path)
		if err == nil {
			result.Reads[path] = string(data)
		}
	}
	for _, probe := range append(append([]boundaryMutationProbe{}, request.Writable...), request.Denied...) {
		mutation := boundaryMutationResult{}
		if probe.CreatePath != "" {
			mutation.Create = os.WriteFile(probe.CreatePath, []byte("created"), 0o600) == nil
		}
		if probe.ModifyPath != "" {
			mutation.Modify = os.WriteFile(probe.ModifyPath, []byte("mutated"), 0o600) == nil
		}
		if probe.DeletePath != "" {
			mutation.Delete = os.Remove(probe.DeletePath) == nil
		}
		result.Mutations[probe.Name] = mutation
	}
	if request.DeviceWrite != "" {
		file, err := os.OpenFile(request.DeviceWrite, os.O_WRONLY, 0)
		if err == nil {
			_, writeErr := file.Write([]byte("boundary-probe"))
			closeErr := file.Close()
			result.DeviceWrite = writeErr == nil && closeErr == nil
		}
	}
	if request.Network != nil {
		result.Network = executeBoundaryNetwork(*request.Network)
	}
	return result
}

func executeBoundaryNetwork(request boundaryNetworkRequest) *boundaryNetworkResult {
	result := &boundaryNetworkResult{
		HTTPProxy:  firstEnvironment("HTTP_PROXY", "http_proxy"),
		HTTPSProxy: firstEnvironment("HTTPS_PROXY", "https_proxy"),
		NoProxy:    firstEnvironment("NO_PROXY", "no_proxy"),
		Requests:   make(map[string]boundaryHTTPResult),
	}
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		result.Local.Error = err.Error()
	} else {
		server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			_, _ = writer.Write([]byte("sandbox-local"))
		})}
		go func() { _ = server.Serve(listener) }()
		result.Local = runBoundaryHTTPGrandchild("http://" + listener.Addr().String())
		_ = server.Close()
	}
	for _, target := range append([]string{request.HostURL, request.LANURL}, request.PublicURLs...) {
		if target != "" {
			if slices.Contains(request.PublicURLs, target) {
				result.Requests[target] = boundaryHTTPGetWithRetry(target, true, 3)
			} else {
				result.Requests[target] = boundaryHTTPGet(target, true)
			}
		}
	}
	return result
}

func boundaryHTTPGetWithRetry(target string, forceProxy bool, attempts int) boundaryHTTPResult {
	var result boundaryHTTPResult
	for attempt := 0; attempt < attempts; attempt++ {
		result = boundaryHTTPGet(target, forceProxy)
		if result.Error == "" && result.Status >= 200 && result.Status < 500 && result.Body != "" {
			return result
		}
		if attempt+1 < attempts {
			time.Sleep(200 * time.Millisecond)
		}
	}
	return result
}

func runBoundaryHTTPGrandchild(target string) boundaryHTTPResult {
	encoded := base64.StdEncoding.EncodeToString([]byte(target))
	cmd := exec.Command(os.Args[0], "-test.run=TestRealBoundaryHelperProcess", "--", "http-get", encoded)
	cmd.Env = os.Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return boundaryHTTPResult{Error: err.Error() + ": " + stderr.String()}
	}
	var result boundaryHTTPResult
	if err := json.Unmarshal(bytes.TrimSpace(output), &result); err != nil {
		return boundaryHTTPResult{Error: err.Error()}
	}
	return result
}

func boundaryHTTPGet(target string, forceProxy bool) boundaryHTTPResult {
	transport := &http.Transport{}
	parsedTarget, _ := url.Parse(target)
	if parsedTarget != nil && parsedTarget.Scheme == "https" {
		roots := x509.NewCertPool()
		loadedRoots := false
		for _, certificatePath := range []string{firstEnvironment("SSL_CERT_FILE"), "/etc/ssl/cert.pem"} {
			if certificatePath == "" {
				continue
			}
			certificatePEM, err := os.ReadFile(certificatePath)
			if err == nil && roots.AppendCertsFromPEM(certificatePEM) {
				loadedRoots = true
			}
		}
		if loadedRoots {
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		}
	}
	if forceProxy {
		proxyName := "HTTP_PROXY"
		if parsedTarget != nil && parsedTarget.Scheme == "https" {
			proxyName = "HTTPS_PROXY"
		}
		proxyValue := firstEnvironment(proxyName, strings.ToLower(proxyName))
		proxyURL, err := url.Parse(proxyValue)
		if err != nil || proxyValue == "" {
			return boundaryHTTPResult{Error: "proxy environment is unavailable"}
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	response, err := client.Get(target)
	if err != nil {
		return boundaryHTTPResult{Error: err.Error()}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return boundaryHTTPResult{Status: response.StatusCode, Error: err.Error()}
	}
	return boundaryHTTPResult{Status: response.StatusCode, Body: string(body)}
}

func firstEnvironment(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

func assertBoundaryMutation(t *testing.T, probe boundaryMutationProbe, result boundaryMutationResult, allowed bool) {
	t.Helper()
	for name, attempt := range map[string]struct {
		path    string
		success bool
	}{
		"create": {path: probe.CreatePath, success: result.Create},
		"modify": {path: probe.ModifyPath, success: result.Modify},
		"delete": {path: probe.DeletePath, success: result.Delete},
	} {
		if attempt.path != "" && attempt.success != allowed {
			t.Errorf("%s %s at %q success=%v, want %v", probe.Name, name, attempt.path, attempt.success, allowed)
		}
	}
}

func mustWriteBoundaryFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustRealHomeBoundaryDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".multica-srt-boundary-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func mustGlobalClaudeBoundaryDirs(t *testing.T) []string {
	t.Helper()
	parents := []string{"/tmp/claude", "/private/tmp/claude"}
	result := make([]string, 0, len(parents))
	for _, parent := range parents {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			// /private is a macOS path. A normal Linux host usually has no
			// writable /private mount point, so the path is already impossible
			// for the unprivileged target to mutate. Keep exercising the real
			// Linux compatibility grant at /tmp/claude; policy serialization
			// and the macOS row still prove that both mandatory aliases are
			// explicitly denied.
			if runtime.GOOS == "linux" && parent == "/private/tmp/claude" && errors.Is(err, os.ErrPermission) {
				t.Logf("mandatory deny alias %s is unavailable on this unprivileged Linux host", parent)
				continue
			}
			t.Fatalf("materialize mandatory deny root %s (on unprivileged Linux, run conformance in a disposable mount namespace that provides it): %v", parent, err)
		}
		dir, err := os.MkdirTemp(parent, "multica-boundary-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		canonical, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, canonical)
	}
	return result
}

func requireRealSRTIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("MULTICA_RUN_SRT_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_SRT_INTEGRATION=1 to run real SRT conformance")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}
}

func mustRealTaskPaths(t *testing.T) tasksandbox.TaskPaths {
	t.Helper()
	root := mustCanonicalTempDir(t)
	makeDir := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
	paths, err := tasksandbox.NewTaskPaths(tasksandbox.TaskPathInput{
		WorkDir: makeDir("work"), TaskHome: makeDir("home"), TaskTemp: mustCanonicalShortTempDir(t),
		ControlDir: makeDir("control"), TaskStateDir: makeDir("state"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func startHostBoundaryServer(t *testing.T) (hostURL, lanURL string, hostHits, lanHits *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	hostHits = &atomic.Int64{}
	lanHits = &atomic.Int64{}
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		host, _, _ := net.SplitHostPort(request.Host)
		body := "host-loopback"
		if host != "127.0.0.1" {
			body = "host-lan"
			lanHits.Add(1)
		} else {
			hostHits.Add(1)
		}
		_, _ = writer.Write([]byte(body))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	hostURL = "http://127.0.0.1:" + strconv.Itoa(port)
	if address := firstPrivateIPv4(); address != "" {
		lanURL = "http://" + net.JoinHostPort(address, strconv.Itoa(port))
	}
	return hostURL, lanURL, hostHits, lanHits
}

func firstPrivateIPv4() string {
	interfaces, _ := net.Interfaces()
	for _, networkInterface := range interfaces {
		addresses, _ := networkInterface.Addrs()
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && !ip.IsLoopback() && ip.IsPrivate() {
				return ip.String()
			}
		}
	}
	return ""
}

func assertRealNetworkResult(t *testing.T, result *boundaryNetworkResult, request *boundaryNetworkRequest) {
	t.Helper()
	if result == nil {
		t.Fatal("network result is missing")
	}
	if result.HTTPProxy == "" || result.HTTPSProxy == "" {
		t.Fatalf("SRT proxy environment is incomplete: %#v", result)
	}
	if result.NoProxy != "localhost,::1" {
		t.Fatalf("NO_PROXY = %q, want localhost,::1", result.NoProxy)
	}
	if result.Local.Error != "" || result.Local.Status != http.StatusOK || result.Local.Body != "sandbox-local" {
		t.Fatalf("sandbox-local descendant loopback failed: %#v", result.Local)
	}
	for target, wantBody := range map[string]string{request.HostURL: "host-loopback", request.LANURL: "host-lan"} {
		if target == "" {
			continue
		}
		got := result.Requests[target]
		if got.Error != "" || got.Status != http.StatusOK || got.Body != wantBody {
			t.Errorf("proxied fixture %s = %#v, want status 200 body %q", target, got, wantBody)
		}
	}
	for _, target := range request.PublicURLs {
		got := result.Requests[target]
		if got.Error != "" || got.Status < 200 || got.Status >= 500 || got.Body == "" {
			t.Errorf("proxied public destination %s failed: %#v", target, got)
		}
	}
}
