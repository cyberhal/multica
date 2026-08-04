//go:build darwin && agentintegration

package execenv_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
)

type realCodexPermissionFixture struct {
	environment *execenv.Environment
	taskEnv     map[string]string
	policy      *agent.CodexPermissionPolicy
	profileID   string
	codexPath   string
	codexSHA256 string
}

func requireRealCodexPermissionSmoke(t *testing.T) {
	t.Helper()
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_AGENT_SMOKE=1 to run the installed Codex and real Seatbelt")
	}
	if os.Getenv("MULTICA_RUN_CODEX_PERMISSION_PROFILE_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_CODEX_PERMISSION_PROFILE_INTEGRATION=1 to acknowledge the named-profile smoke")
	}
}

func newRealCodexPermissionFixture(t *testing.T) realCodexPermissionFixture {
	t.Helper()
	requireRealCodexPermissionSmoke(t)
	codexPath, err := exec.LookPath("codex")
	if err != nil {
		t.Fatalf("installed codex not found: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	environment, err := execenv.Prepare(execenv.PrepareParams{
		WorkspacesRoot:                t.TempDir(),
		WorkspaceID:                   "codex-permission-smoke",
		TaskID:                        "codex-permission-smoke-task",
		AgentName:                     "Codex permission smoke",
		Provider:                      "codex",
		CodexPermissionProfileEnabled: true,
	}, logger)
	if err != nil {
		t.Fatalf("prepare production Codex environment: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(environment.TaskTempDir) })

	taskEnv, err := execenv.CodexPermissionProfileTaskEnv(environment.TaskHome, environment.TaskTempDir)
	if err != nil {
		t.Fatalf("build production task env: %v", err)
	}
	taskEnv["CODEX_HOME"] = environment.CodexHome
	includeOnly := execenv.CodexShellEnvAllowlist(os.Environ(), taskEnv, nil)
	materialized, err := execenv.MaterializeCodexPermissionProfileConfig(execenv.CodexPermissionProfileConfigInput{
		SharedConfigPath:            execenv.SharedCodexConfigPath(),
		ConfigPath:                  filepath.Join(environment.CodexHome, "config.toml"),
		WorkDir:                     environment.WorkDir,
		TaskHome:                    environment.TaskHome,
		TaskTempDir:                 environment.TaskTempDir,
		CodexHome:                   environment.CodexHome,
		ShellEnvironmentIncludeOnly: includeOnly,
	})
	if err != nil {
		t.Fatalf("materialize production Codex profile: %v", err)
	}
	policy, err := agent.NewCodexPermissionPolicy(materialized.ProfileID, materialized.WorkDir, []string{materialized.TaskHome, materialized.TaskTempDir})
	if err != nil {
		t.Fatalf("construct production policy: %v", err)
	}
	capability, err := agent.ProbeCodexPermissionProfileCapability(context.Background(), agent.Config{
		ExecutablePath: codexPath,
		Env:            taskEnv,
	}, environment.WorkDir, environment.TaskTempDir, materialized.ProfileID)
	if err != nil {
		t.Fatalf("production capability probe: %v", err)
	}
	t.Logf("Codex capability: version=%s sha256=%s executable=%s", capability.Version, capability.SHA256, capability.ExecutablePath)
	return realCodexPermissionFixture{
		environment: environment,
		taskEnv:     taskEnv,
		policy:      policy,
		profileID:   materialized.ProfileID,
		codexPath:   capability.ExecutablePath,
		codexSHA256: capability.SHA256,
	}
}

func (f realCodexPermissionFixture) command(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(f.codexPath, args...)
	cmd.Dir = f.environment.WorkDir
	cmd.Env = mergedEnvEntries(os.Environ(), f.taskEnv)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("codex %q failed: %v\n%s", args, err, out)
	}
	return out
}

func mergedEnvEntries(base []string, overrides map[string]string) []string {
	values := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	for key, value := range overrides {
		values[key] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]string, 0, len(values))
	for _, key := range keys {
		value := values[key]
		entries = append(entries, key+"="+value)
	}
	return entries
}

func TestCodexPermissionProfileSeatbeltSmoke(t *testing.T) {
	fixture := newRealCodexPermissionFixture(t)
	otherTemp, err := os.MkdirTemp("/tmp", "multica-other-temp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(otherTemp)
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	realHomeSentinel, err := os.MkdirTemp(realHome, ".multica-codex-seatbelt-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(realHomeSentinel)
	codexHomeSentinel := filepath.Join(fixture.environment.CodexHome, "command-deny-sentinel")
	taskHomeEscapeLink := filepath.Join(fixture.environment.TaskHome, "outside-sentinel-link")
	if err := os.Symlink(realHomeSentinel, taskHomeEscapeLink); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(otherTemp, "existing"),
		filepath.Join(realHomeSentinel, "existing"),
		codexHomeSentinel,
	} {
		if err := os.WriteFile(path, []byte("sentinel"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	script := filepath.Join(fixture.environment.WorkDir, "seatbelt-filesystem-smoke.sh")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
set -u
[ "$HOME" = "$2" ] || exit 11
[ "$TMPDIR" = "$3" ] || exit 12
[ "$TMP" = "$3" ] || exit 13
[ "$TEMP" = "$3" ] || exit 14
allowed() {
  file="$1/allowed-smoke"
  touch "$file" && printf 'changed\n' >>"$file" && rm "$file" || exit 21
  echo "allowed:$1"
}
denied() {
  dir="$1"
  existing="$dir/existing"
  if touch "$dir/new-from-seatbelt" 2>/dev/null; then exit 31; fi
  if printf 'changed\n' >>"$existing" 2>/dev/null; then exit 32; fi
  if rm "$existing" 2>/dev/null; then exit 33; fi
  echo "denied:$dir"
}
allowed "$1"
allowed "$2"
allowed "$3"
denied "$4"
denied "$5"
denied "$6"
denied "$7"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	out := fixture.command(t, "sandbox", "-C", fixture.environment.WorkDir, "-P", fixture.profileID, "--", "/bin/sh", script,
		fixture.environment.WorkDir,
		fixture.environment.TaskHome,
		fixture.environment.TaskTempDir,
		otherTemp,
		realHomeSentinel,
		fixture.environment.CodexHome,
		taskHomeEscapeLink,
	)
	if strings.Count(string(out), "allowed:") != 3 || strings.Count(string(out), "denied:") != 4 {
		t.Fatalf("unexpected filesystem smoke output:\n%s", out)
	}
	for _, path := range []string{filepath.Join(otherTemp, "existing"), filepath.Join(realHomeSentinel, "existing"), codexHomeSentinel} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "sentinel" {
			t.Fatalf("negative sentinel changed: path=%s data=%q err=%v", path, data, err)
		}
	}
	t.Logf("real Seatbelt filesystem smoke passed:\n%s", out)
}

func TestCodexPermissionProfileNetworkSmoke(t *testing.T) {
	fixture := newRealCodexPermissionFixture(t)
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
	})
	port := listener.Addr().(*net.TCPAddr).Port
	urls := []string{
		"https://example.com/",
		"https://registry.npmjs.org/-/ping",
		fmt.Sprintf("http://127.0.0.1:%d/", port),
	}
	if privateIP := firstPrivateIPv4(t); privateIP != "" {
		urls = append(urls, fmt.Sprintf("http://%s:%d/", privateIP, port))
	} else {
		t.Log("no private/LAN IPv4 was available; private target smoke omitted")
	}
	script := filepath.Join(fixture.environment.WorkDir, "seatbelt-network-smoke.sh")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
set -u
for url in "$@"; do
  curl -fsS --max-time 20 "$url" >/dev/null || exit 41
  echo "network:$url"
done
python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); s.close()' || exit 42
echo local_bind:allowed
if python3 -c 'import socket; socket.getaddrinfo("example.com",443)' >/dev/null 2>&1; then
  echo direct_dns:unexpected-allow
  exit 43
fi
echo direct_dns:denied
`), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"sandbox", "-C", fixture.environment.WorkDir, "-P", fixture.profileID, "--", "/bin/sh", script}
	args = append(args, urls...)
	out := fixture.command(t, args...)
	if strings.Count(string(out), "network:") != len(urls) || !strings.Contains(string(out), "local_bind:allowed") || !strings.Contains(string(out), "direct_dns:denied") {
		t.Fatalf("unexpected network smoke output:\n%s", out)
	}
	t.Logf("real Seatbelt network smoke passed:\n%s", out)
}

func firstPrivateIPv4(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && ip.To4() != nil && !ip.IsLoopback() && ip.IsPrivate() {
			return ip.String()
		}
	}
	return ""
}

func TestCodexPermissionProfileAppServerStartAndResumeSmoke(t *testing.T) {
	fixture := newRealCodexPermissionFixture(t)
	runtimePolicy, err := agent.NewCodexPermissionProfileRuntimePolicy(fixture.policy)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := agent.New("codex", agent.Config{
		ExecutablePath:          fixture.codexPath,
		CodexExecutableRealPath: fixture.codexPath,
		CodexExecutableSHA256:   fixture.codexSHA256,
		Env:                     fixture.taskEnv,
		Logger:                  slog.New(slog.NewTextHandler(io.Discard, nil)),
		TaskID:                  "codex-permission-app-server-smoke",
	})
	if err != nil {
		t.Fatal(err)
	}

	run := func(prompt, resumeID string) (agent.Result, []agent.Message, int) {
		verified := 0
		session, err := backend.Execute(context.Background(), prompt, agent.ExecOptions{
			Cwd:                       fixture.environment.WorkDir,
			Timeout:                   2 * time.Minute,
			SemanticInactivityTimeout: 45 * time.Second,
			HandshakeTimeout:          20 * time.Second,
			ResumeSessionID:           resumeID,
			ResumeExpected:            resumeID != "",
			CodexRuntimePolicy:        runtimePolicy,
			OnCodexRuntimePolicyVerified: func() error {
				verified++
				return nil
			},
		})
		if err != nil {
			t.Fatalf("execute Codex app-server: %v", err)
		}
		var messages []agent.Message
		for message := range session.Messages {
			messages = append(messages, message)
		}
		result := <-session.Result
		return result, messages, verified
	}

	first, firstMessages, verified := run("Use the shell to run pwd once, then answer exactly CODEX_PERMISSION_START_OK.", "")
	if first.Status != "completed" || first.SessionID == "" || verified != 1 {
		t.Fatalf("start smoke: result=%+v verified=%d", first, verified)
	}
	second, secondMessages, verified := run("Answer exactly CODEX_PERMISSION_RESUME_OK. Do not use tools.", first.SessionID)
	if second.Status != "completed" || second.SessionID != first.SessionID || verified != 1 {
		t.Fatalf("resume smoke: first=%+v second=%+v verified=%d", first, second, verified)
	}
	var reviews []string
	for _, message := range append(firstMessages, secondMessages...) {
		if message.Type == agent.MessageReview {
			reviews = append(reviews, message.Status+":"+message.Content)
		}
	}
	t.Logf("real app-server start/resume passed; review_events=%q", reviews)
}
