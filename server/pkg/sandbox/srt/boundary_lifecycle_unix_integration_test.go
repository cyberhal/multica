//go:build srtintegration && !windows

package srt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

type lifecycleHelperRequest struct {
	Mode          string `json:"mode"`
	PIDFile       string `json:"pid_file"`
	InfoFile      string `json:"info_file,omitempty"`
	CommandFile   string `json:"command_file,omitempty"`
	ResultFile    string `json:"result_file,omitempty"`
	HeartbeatFile string `json:"heartbeat_file,omitempty"`
}

type lifecycleProxyInfo struct {
	PID        int    `json:"pid"`
	HTTPProxy  string `json:"http_proxy"`
	HTTPSProxy string `json:"https_proxy"`
}

type lifecycleProxyCommand struct {
	Sequence int    `json:"sequence"`
	Target   string `json:"target"`
}

type lifecycleProxyResult struct {
	Sequence int                `json:"sequence"`
	Response boundaryHTTPResult `json:"response"`
}

func TestRealCancellation(t *testing.T) {
	requireRealSRTIntegration(t)
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}

	t.Run("cancel-during-initialize", func(t *testing.T) {
		paths := mustRealTaskPaths(t)
		launcher := mustRealLauncher(t, installation, paths)
		pidFile := filepath.Join(paths.WorkDir(), "target.pid")
		process := prepareLifecycleProcess(t, launcher, paths.WorkDir(), lifecycleHelperRequest{
			Mode:    "term-ignore",
			PIDFile: pidFile,
		}, agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		})
		boundaryID := lifecycleBoundaryID(t, process)
		t.Cleanup(func() { _ = process.Finish() })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(5*time.Millisecond, cancel)
		err := process.Start(ctx)
		bridgePID := process.PID()
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("Start() error = %v, want context cancellation before readiness", err)
		}
		if bridgePID > 0 && !waitForProcessExit(bridgePID, 5*time.Second) {
			t.Fatalf("bridge pid %d survived canceled initialization", bridgePID)
		}
		if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("target launched despite canceled initialization: stat error=%v", err)
		}
		if err := process.Finish(); err != nil {
			t.Fatal(err)
		}
		assertNoMarkedBoundaryProcesses(t, boundaryID)
		assertNoRuntimeSockets(t, paths.TaskTemp())
	})

	for _, testCase := range []struct {
		name        string
		mode        string
		termination agent.TerminationPolicy
		normalExit  bool
	}{
		{
			name:       "normal-exit",
			mode:       "normal-background",
			normalExit: true,
			termination: agent.TerminationPolicy{
				Mode:      agent.TerminationImmediateTreeKill,
				WaitDelay: 5 * time.Second,
			},
		},
		{
			name:       "normal-exit-detached-grandchild",
			mode:       "normal-detached-exit",
			normalExit: true,
			termination: agent.TerminationPolicy{
				Mode:      agent.TerminationImmediateTreeKill,
				WaitDelay: 5 * time.Second,
			},
		},
		{
			name: "graceful-term",
			mode: "term-exit",
			termination: agent.TerminationPolicy{
				Mode:        agent.TerminationGracefulThenTreeKill,
				GracePeriod: 2 * time.Second,
				WaitDelay:   5 * time.Second,
			},
		},
		{
			name: "term-ignore-forced-kill",
			mode: "term-ignore",
			termination: agent.TerminationPolicy{
				Mode:        agent.TerminationGracefulThenTreeKill,
				GracePeriod: 100 * time.Millisecond,
				WaitDelay:   5 * time.Second,
			},
		},
		{
			name: "detached-grandchild",
			mode: "detached-hold",
			termination: agent.TerminationPolicy{
				Mode:      agent.TerminationImmediateTreeKill,
				WaitDelay: 5 * time.Second,
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			paths := mustRealTaskPaths(t)
			launcher := mustRealLauncher(t, installation, paths)
			pidFile := filepath.Join(paths.WorkDir(), "observed.pid")
			heartbeatFile := filepath.Join(paths.WorkDir(), "observed.heartbeat")
			process := prepareLifecycleProcess(t, launcher, paths.WorkDir(), lifecycleHelperRequest{
				Mode:          testCase.mode,
				PIDFile:       pidFile,
				HeartbeatFile: heartbeatFile,
			}, testCase.termination)
			boundaryID := lifecycleBoundaryID(t, process)
			t.Cleanup(func() { _ = process.Finish() })
			if err := process.Start(context.Background()); err != nil {
				_ = process.Finish()
				t.Fatal(err)
			}
			observedPID := waitForPIDFile(t, pidFile, 5*time.Second)
			t.Cleanup(func() { terminateFixturePID(observedPID) })
			if testCase.normalExit {
				waitForHeartbeatFile(t, heartbeatFile, 5*time.Second)
			} else {
				waitForHeartbeatProgress(t, heartbeatFile, 5*time.Second)
			}
			if testCase.normalExit {
				if err := process.Wait(); err != nil {
					t.Fatal(err)
				}
			} else if err := process.Terminate(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := process.Finish(); err != nil {
				t.Fatal(err)
			}
			assertLifecycleProcessStopped(t, observedPID, heartbeatFile, testCase.name)
			assertNoMarkedBoundaryProcesses(t, boundaryID)
			assertNoRuntimeSockets(t, paths.TaskTemp())
		})
	}

	// This is deliberately stronger than an ordinary detached child: the
	// intermediate parent exits before task cancellation, so a platform must
	// retain a kernel-level containment handle rather than rely on a PPID walk.
	t.Run("detached-reparent-before-cancel", func(t *testing.T) {
		paths := mustRealTaskPaths(t)
		launcher := mustRealLauncher(t, installation, paths)
		pidFile := filepath.Join(paths.WorkDir(), "orphan.pid")
		heartbeatFile := filepath.Join(paths.WorkDir(), "orphan.heartbeat")
		process := prepareLifecycleProcess(t, launcher, paths.WorkDir(), lifecycleHelperRequest{
			Mode:          "orphan-detached-hold",
			PIDFile:       pidFile,
			HeartbeatFile: heartbeatFile,
		}, agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		})
		boundaryID := lifecycleBoundaryID(t, process)
		t.Cleanup(func() { _ = process.Finish() })
		if err := process.Start(context.Background()); err != nil {
			_ = process.Finish()
			t.Fatal(err)
		}
		orphanPID := waitForPIDFile(t, pidFile, 5*time.Second)
		waitForHeartbeatProgress(t, heartbeatFile, 5*time.Second)
		intermediatePID := waitForPIDFile(t, pidFile+".parent", 5*time.Second)
		_ = waitForPIDFile(t, pidFile+".intermediate-reaped", 5*time.Second)
		t.Cleanup(func() { terminateFixturePID(orphanPID) })
		if runtime.GOOS == "linux" {
			t.Logf("detached namespace pid %d outlived intermediate namespace pid %d before task cancellation", orphanPID, intermediatePID)
		} else if waitForReparentOrExit(t, orphanPID, intermediatePID, 5*time.Second) {
			t.Logf("detached pid %d reparented before task cancellation", orphanPID)
		} else {
			t.Logf("SRT removed detached pid %d when its intermediate parent exited", orphanPID)
		}
		if err := process.Terminate(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := process.Finish(); err != nil {
			t.Fatal(err)
		}
		assertLifecycleProcessStopped(t, orphanPID, heartbeatFile, "detached-reparent-before-cancel")
		assertNoMarkedBoundaryProcesses(t, boundaryID)
		assertNoRuntimeSockets(t, paths.TaskTemp())
	})
}

func TestRealNetworkConcurrentTasks(t *testing.T) {
	requireRealSRTIntegration(t)
	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}
	hostURL, _, hostHits, _ := startHostBoundaryServer(t)

	type runningTask struct {
		paths      tasksandbox.TaskPaths
		process    agent.RuntimeProcess
		request    lifecycleHelperRequest
		info       lifecycleProxyInfo
		boundaryID string
	}
	startTask := func(name string) *runningTask {
		paths := mustRealTaskPaths(t)
		request := lifecycleHelperRequest{
			Mode:          "proxy-command-hold",
			InfoFile:      filepath.Join(paths.WorkDir(), name+"-proxy.json"),
			CommandFile:   filepath.Join(paths.WorkDir(), name+"-command.json"),
			ResultFile:    filepath.Join(paths.WorkDir(), name+"-result.json"),
			HeartbeatFile: filepath.Join(paths.WorkDir(), name+"-heartbeat"),
		}
		process := prepareLifecycleProcess(t, mustRealLauncher(t, installation, paths), paths.WorkDir(), request, agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		})
		t.Cleanup(func() { _ = process.Finish() })
		if err := process.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		info := waitForLifecycleJSON[lifecycleProxyInfo](t, request.InfoFile, 5*time.Second, func(value lifecycleProxyInfo) bool {
			return value.PID > 0 && value.HTTPProxy != "" && value.HTTPSProxy != ""
		})
		waitForHeartbeatProgress(t, request.HeartbeatFile, 5*time.Second)
		t.Cleanup(func() { terminateFixturePID(info.PID) })
		return &runningTask{paths: paths, process: process, request: request, info: info, boundaryID: lifecycleBoundaryID(t, process)}
	}

	first := startTask("first")
	second := startTask("second")
	if first.process.PID() == second.process.PID() {
		t.Fatal("concurrent tasks share bridge process identity")
	}
	if first.info.HTTPProxy == second.info.HTTPProxy || first.info.HTTPSProxy == second.info.HTTPSProxy {
		t.Fatalf("concurrent tasks share proxy endpoints: first=%#v second=%#v", first.info, second.info)
	}

	runRequest := func(task *runningTask, sequence int) {
		writeLifecycleJSON(t, task.request.CommandFile, lifecycleProxyCommand{Sequence: sequence, Target: hostURL})
		result := waitForLifecycleJSON[lifecycleProxyResult](t, task.request.ResultFile, 5*time.Second, func(value lifecycleProxyResult) bool {
			return value.Sequence == sequence
		})
		if result.Response.Error != "" || result.Response.Status != 200 || result.Response.Body != "host-loopback" {
			t.Fatalf("task proxy request failed: %#v", result)
		}
	}
	runRequest(first, 1)
	runRequest(second, 1)
	hitsBeforeCleanup := hostHits.Load()
	if err := first.process.Terminate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := first.process.Finish(); err != nil {
		t.Fatal(err)
	}
	assertLifecycleProcessStopped(t, first.info.PID, first.request.HeartbeatFile, "first-concurrent-task")
	assertNoMarkedBoundaryProcesses(t, first.boundaryID)
	runRequest(second, 2)
	if hostHits.Load() <= hitsBeforeCleanup {
		t.Fatal("second task proxy stopped serving after first task cleanup")
	}
	if err := second.process.Terminate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.process.Finish(); err != nil {
		t.Fatal(err)
	}
	assertLifecycleProcessStopped(t, second.info.PID, second.request.HeartbeatFile, "second-concurrent-task")
	assertNoMarkedBoundaryProcesses(t, second.boundaryID)
	assertNoRuntimeSockets(t, first.paths.TaskTemp())
	assertNoRuntimeSockets(t, second.paths.TaskTemp())
}

func TestRealBoundaryLifecycleHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SRT_LIFECYCLE_HELPER") != "1" {
		return
	}
	separator := -1
	for index, arg := range os.Args {
		if arg == "--" {
			separator = index
			break
		}
	}
	if separator < 0 || len(os.Args) != separator+2 {
		os.Exit(81)
	}
	payload, err := base64.StdEncoding.DecodeString(os.Args[separator+1])
	if err != nil {
		os.Exit(82)
	}
	var request lifecycleHelperRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		os.Exit(83)
	}
	switch request.Mode {
	case "normal-background":
		child := exec.Command(os.Args[0], "-test.run=TestRealBoundaryLifecycleHelperProcess", "--", encodeLifecycleRequest(lifecycleHelperRequest{
			Mode:          "term-ignore",
			PIDFile:       request.PIDFile,
			HeartbeatFile: request.HeartbeatFile,
		}))
		child.Env = os.Environ()
		if err := child.Start(); err != nil {
			os.Exit(84)
		}
		waitForLifecycleChildReady(request.PIDFile, child.Process.Pid)
		os.Exit(0)
	case "normal-detached-exit":
		startDetachedLifecycleChild(request.PIDFile, request.HeartbeatFile)
		os.Exit(0)
	case "term-exit":
		startLifecycleHeartbeat(request.HeartbeatFile)
		mustWriteLifecyclePID(request.PIDFile, os.Getpid())
		channel := make(chan os.Signal, 1)
		signal.Notify(channel, syscall.SIGTERM)
		<-channel
		os.Exit(0)
	case "term-ignore":
		signal.Ignore(syscall.SIGTERM)
		startLifecycleHeartbeat(request.HeartbeatFile)
		if request.PIDFile != "" {
			mustWriteLifecyclePID(request.PIDFile, os.Getpid())
		}
		select {}
	case "detached-hold":
		startDetachedLifecycleChild(request.PIDFile, request.HeartbeatFile)
		select {}
	case "orphan-detached-hold":
		child := exec.Command(os.Args[0], "-test.run=TestRealBoundaryLifecycleHelperProcess", "--", encodeLifecycleRequest(lifecycleHelperRequest{
			Mode:          "spawn-detached-exit",
			PIDFile:       request.PIDFile,
			HeartbeatFile: request.HeartbeatFile,
		}))
		child.Env = os.Environ()
		if err := child.Run(); err != nil {
			os.Exit(85)
		}
		mustWriteLifecyclePID(request.PIDFile+".intermediate-reaped", os.Getpid())
		select {}
	case "spawn-detached-exit":
		mustWriteLifecyclePID(request.PIDFile+".parent", os.Getpid())
		startDetachedLifecycleChild(request.PIDFile, request.HeartbeatFile)
		os.Exit(0)
	case "proxy-command-hold":
		signal.Ignore(syscall.SIGTERM)
		startLifecycleHeartbeat(request.HeartbeatFile)
		mustWriteLifecycleJSON(request.InfoFile, lifecycleProxyInfo{
			PID:        os.Getpid(),
			HTTPProxy:  firstEnvironment("HTTP_PROXY", "http_proxy"),
			HTTPSProxy: firstEnvironment("HTTPS_PROXY", "https_proxy"),
		})
		lastSequence := 0
		for {
			data, err := os.ReadFile(request.CommandFile)
			if err == nil {
				var command lifecycleProxyCommand
				if json.Unmarshal(data, &command) == nil && command.Sequence > lastSequence && command.Target != "" {
					mustWriteLifecycleJSON(request.ResultFile, lifecycleProxyResult{
						Sequence: command.Sequence,
						Response: boundaryHTTPGet(command.Target, true),
					})
					lastSequence = command.Sequence
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	default:
		os.Exit(86)
	}
}

func mustRealLauncher(t *testing.T, installation Installation, paths tasksandbox.TaskPaths) agent.RuntimeProcessLauncher {
	t.Helper()
	policy, err := NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}
	return launcher
}

func prepareLifecycleProcess(t *testing.T, launcher agent.RuntimeProcessLauncher, workDir string, request lifecycleHelperRequest, termination agent.TerminationPolicy) agent.RuntimeProcess {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable:  executable,
		Args:        []string{"-test.run=TestRealBoundaryLifecycleHelperProcess", "--", base64.StdEncoding.EncodeToString(payload)},
		Dir:         workDir,
		Env:         append(os.Environ(), "GO_WANT_SRT_LIFECYCLE_HELPER=1"),
		Termination: termination,
	})
	if err != nil {
		t.Fatal(err)
	}
	return process
}

func encodeLifecycleRequest(request lifecycleHelperRequest) string {
	payload, _ := json.Marshal(request)
	return base64.StdEncoding.EncodeToString(payload)
}

func startDetachedLifecycleChild(pidFile, heartbeatFile string) {
	readyFile := pidFile + ".ready"
	child := exec.Command(os.Args[0], "-test.run=TestRealBoundaryLifecycleHelperProcess", "--", encodeLifecycleRequest(lifecycleHelperRequest{
		Mode:          "term-ignore",
		PIDFile:       readyFile,
		HeartbeatFile: heartbeatFile,
	}))
	child.Env = os.Environ()
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		os.Exit(87)
	}
	mustWriteLifecyclePID(pidFile, child.Process.Pid)
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(readyFile)
		if err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(child.Process.Pid) {
			return
		}
		if time.Now().After(deadline) {
			os.Exit(89)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustWriteLifecyclePID(path string, pid int) {
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		os.Exit(88)
	}
}

func mustWriteLifecycleJSON(path string, value any) {
	data, err := json.Marshal(value)
	if err != nil || os.WriteFile(path, data, 0o600) != nil {
		os.Exit(90)
	}
}

func writeLifecycleJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitForLifecycleJSON[T any](t *testing.T, path string, timeout time.Duration, ready func(T) bool) T {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var value T
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &value) == nil && ready(value) {
			return value
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for lifecycle JSON %q", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func terminateFixturePID(pid int) {
	if pid <= 0 || runtime.GOOS == "linux" {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func startLifecycleHeartbeat(path string) {
	if path == "" {
		return
	}
	write := func(sequence int) {
		if err := os.WriteFile(path, []byte(strconv.Itoa(sequence)), 0o600); err != nil {
			os.Exit(91)
		}
	}
	write(1)
	go func() {
		sequence := 2
		for {
			time.Sleep(25 * time.Millisecond)
			write(sequence)
			sequence++
		}
	}()
}

func waitForLifecycleChildReady(path string, pid int) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(pid) {
			return
		}
		if time.Now().After(deadline) {
			os.Exit(92)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForHeartbeatProgress(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	first := ""
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			current := string(data)
			if first == "" {
				first = current
			} else if current != first {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("heartbeat %q did not make progress", path)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitForHeartbeatFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("heartbeat %q was not created", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertLifecycleProcessStopped(t *testing.T, pid int, heartbeatFile, name string) {
	t.Helper()
	if runtime.GOOS == "darwin" && !waitForDarwinProcessStopped(pid, 5*time.Second) {
		t.Fatalf("observed runtime pid %d survived %s", pid, name)
	}
	first, err := os.ReadFile(heartbeatFile)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	second, err := os.ReadFile(heartbeatFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("runtime heartbeat %q continued after %s cleanup", heartbeatFile, name)
	}
}

func lifecycleBoundaryID(t *testing.T, process agent.RuntimeProcess) string {
	t.Helper()
	bridge, ok := process.(*bridgeProcess)
	if !ok || bridge.boundaryID == "" {
		t.Fatalf("runtime process %T has no SRT boundary identity", process)
	}
	return bridge.boundaryID
}

func assertNoMarkedBoundaryProcesses(t *testing.T, boundaryID string) {
	t.Helper()
	pids, err := markedProcessPIDs(boundaryID)
	if err != nil {
		t.Fatalf("scan host processes for boundary %s: %v", boundaryID, err)
	}
	if len(pids) != 0 {
		output, _ := exec.Command("/bin/ps", "-o", "pid=,ppid=,pgid=,state=,command=", "-p", joinPIDs(pids)).CombinedOutput()
		t.Fatalf("host processes survived SRT boundary %s cleanup: pids=%v ps=%q", boundaryID, pids, output)
	}
}

func joinPIDs(pids []int) string {
	values := make([]string, len(pids))
	for index, pid := range pids {
		values[index] = strconv.Itoa(pid)
	}
	return strings.Join(values, ",")
}

func waitForDarwinProcessStopped(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	testBinary := filepath.Base(os.Args[0])
	for {
		output, err := exec.Command("/bin/ps", "-o", "state=,command=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return true
		}
		fields := strings.Fields(string(output))
		if len(fields) == 0 || strings.HasPrefix(fields[0], "Z") || !strings.Contains(string(output), testBinary) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForReparentOrExit(t *testing.T, pid, unwanted int, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return false
		}
		output, err := exec.Command("/bin/ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err == nil {
			parent, parseErr := strconv.Atoi(strings.TrimSpace(string(output)))
			if parseErr == nil && parent != unwanted {
				return true
			}
		}
		if time.Now().After(deadline) {
			output, _ := exec.Command("/bin/ps", "-o", "pid=,ppid=,pgid=,state=,command=", "-p", strconv.Itoa(pid)+","+strconv.Itoa(unwanted)).CombinedOutput()
			t.Fatalf("pid %d remained parented to exited intermediate pid %d: ps=%q", pid, unwanted, output)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertNoRuntimeSockets(t *testing.T, root string) {
	t.Helper()
	var sockets []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSocket != 0 {
			sockets = append(sockets, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sockets) != 0 {
		t.Fatalf("SRT runtime sockets survived cleanup: %v", sockets)
	}
}
