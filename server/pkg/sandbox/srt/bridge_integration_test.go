//go:build srtintegration

package srt

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestInstalledSRTBridge(t *testing.T) {
	if os.Getenv("MULTICA_RUN_SRT_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_SRT_INTEGRATION=1 to run the installed SRT bridge")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Anthropic SRT is intentionally unsupported on Windows")
	}

	installation, err := NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}
	workDir := mustCanonicalTempDir(t)
	taskHome := mustCanonicalTempDir(t)
	taskTemp := mustCanonicalShortTempDir(t)
	stateDir := mustCanonicalTempDir(t)
	controlDir := mustCanonicalTempDir(t)
	config, err := json.Marshal(map[string]any{
		"network": map[string]any{
			"allowedDomains":    []string{},
			"deniedDomains":     []string{},
			"strictAllowlist":   false,
			"allowLocalBinding": true,
		},
		"filesystem": map[string]any{
			"denyRead":  []string{},
			"allowRead": []string{},
			"allowWrite": []string{
				workDir,
				taskHome,
				taskTemp,
				stateDir,
			},
			"denyWrite": []string{"/tmp/claude", "/private/tmp/claude"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := newBridgeLauncher(installation, controlDir, config)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"installed", "with spaces", "single'quote", "世界", "line one\nline two"}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: executable,
		Args: append([]string{
			"-test.run=TestSRTBridgeHelperProcess",
			"--",
		}, wantArgs...),
		Dir: workDir,
		Env: replaceEnvironment(os.Environ(), map[string]string{
			"GO_WANT_SRT_BRIDGE_HELPER": "1",
			"BRIDGE_MARKER":             "installed-srt",
			"HOME":                      taskHome,
			"CLAUDE_CODE_TMPDIR":        taskTemp,
			"TMPDIR":                    taskTemp,
		}),
		Termination: agent.TerminationPolicy{
			Mode:      agent.TerminationImmediateTreeKill,
			WaitDelay: 5 * time.Second,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer process.Finish()
	stdin, err := process.StdinPipe()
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
	startCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := process.Start(startCtx); err != nil {
		t.Fatalf("start installed SRT bridge: %v; stderr=%s", err, stderr.String())
	}

	payload := bytes.Repeat([]byte("binary\x00payload\n"), 1<<16)
	readDone := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(stdout)
		readDone <- data
	}()
	if _, err := stdin.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatalf("installed SRT runtime failed: %v; stderr=%s", err, stderr.String())
	}
	if got := <-readDone; !bytes.Equal(got, payload) {
		t.Fatalf("installed SRT stdout changed: got %d bytes, want %d", len(got), len(payload))
	}
	var metadata bridgeHelperMetadata
	if err := json.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &metadata); err != nil {
		t.Fatalf("decode installed SRT helper metadata: %v; stderr=%s", err, stderr.String())
	}
	if !equalStrings(metadata.Args, wantArgs) || metadata.Cwd != workDir || metadata.Marker != "installed-srt" {
		t.Fatalf("installed SRT changed launch contract: %#v", metadata)
	}
}

func mustCanonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func mustCanonicalShortTempDir(t *testing.T) string {
	t.Helper()
	root := "/tmp"
	if runtime.GOOS == "darwin" {
		root = "/private/tmp"
	}
	dir, err := os.MkdirTemp(root, "multica-srt-")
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

func replaceEnvironment(base []string, overrides map[string]string) []string {
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, replaced := overrides[name]; replaced {
			continue
		}
		result = append(result, entry)
	}
	for name, value := range overrides {
		result = append(result, name+"="+value)
	}
	return result
}
