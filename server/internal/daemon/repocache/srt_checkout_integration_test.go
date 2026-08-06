//go:build srtintegration && !windows

package repocache

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

func TestRealSRTCanUseIsolatedCheckoutWithoutWritingCache(t *testing.T) {
	if os.Getenv("MULTICA_RUN_SRT_INTEGRATION") != "1" {
		t.Skip("set MULTICA_RUN_SRT_INTEGRATION=1 to run real SRT checkout conformance")
	}
	installation, err := srt.NewInstallationResolver().Resolve(context.Background(), os.Getenv("PATH"))
	if err != nil {
		t.Fatalf("resolve installed SRT: %v", err)
	}

	sourceRepo := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync(context.Background(), "ws-srt", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatal(err)
	}
	workDir := shortSRTTempDir(t, "work")
	checkout, err := cache.CreateWorktree(context.Background(), WorktreeParams{
		WorkspaceID:         "ws-srt",
		RepoURL:             sourceRepo,
		WorkDir:             workDir,
		AgentName:           "SRT Conformance",
		TaskID:              "task-real-srt-checkout",
		IsolatedGitMetadata: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	barePath := cache.Lookup("ws-srt", sourceRepo)
	cacheObject, _ := firstMatchingObjectPair(t, barePath, checkout.Path)
	controlRoot := checkoutControlRootPath(checkout.Path)

	paths, err := tasksandbox.NewTaskPaths(tasksandbox.TaskPathInput{
		WorkDir:      workDir,
		TaskHome:     shortSRTTempDir(t, "home"),
		TaskTemp:     shortSRTTempDir(t, "temp"),
		ControlDir:   shortSRTTempDir(t, "control"),
		TaskStateDir: shortSRTTempDir(t, "state"),
	})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := srt.NewPolicy(paths)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := srt.NewLauncher(installation, policy)
	if err != nil {
		t.Fatal(err)
	}

	scriptDir := shortSRTTempDir(t, "script")
	scriptPath := filepath.Join(scriptDir, "git-checkout-proof")
	script := `#!/bin/sh
set -eu
repo="$1"
cache="$2"
cache_object="$3"
control_root="$4"
git -C "$repo" status --short
git -C "$repo" checkout -b srt-proof
printf 'written inside SRT\n' > "$repo/srt-proof.txt"
git -C "$repo" add srt-proof.txt
git -C "$repo" -c user.name='SRT Test' -c user.email='srt@example.test' commit -m 'SRT checkout proof'
git -C "$repo" rev-parse --verify refs/heads/srt-proof
if git -C "$cache" config multica.srt-mutated true 2>/dev/null; then
  exit 42
fi
if ln "$cache_object" "$repo/.git/objects/multica-hardlink-probe" 2>/dev/null; then
  rm -f "$repo/.git/objects/multica-hardlink-probe"
  exit 43
fi
if touch "$control_root/srt-control-root-probe" 2>/dev/null; then
  rm -f "$control_root/srt-control-root-probe"
  exit 44
fi
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	process, err := launcher.Prepare(context.Background(), agent.RuntimeProcessSpec{
		Executable: scriptPath,
		Args:       []string{checkout.Path, barePath, cacheObject, controlRoot},
		Dir:        workDir,
		Env:        os.Environ(),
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
		_ = process.Finish()
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := process.SetStderr(&stderr); err != nil {
		_ = process.Finish()
		t.Fatal(err)
	}
	if err := process.Start(context.Background()); err != nil {
		_ = process.Finish()
		t.Fatalf("start SRT Git proof: %v; stderr=%s", err, stderr.String())
	}
	readDone := make(chan []byte, 1)
	go func() {
		output, _ := io.ReadAll(stdout)
		readDone <- output
	}()
	waitErr := process.Wait()
	output := <-readDone
	finishErr := process.Finish()
	if waitErr != nil || finishErr != nil {
		t.Fatalf("SRT Git proof failed: wait=%v finish=%v stdout=%s stderr=%s", waitErr, finishErr, output, stderr.String())
	}
	if got := gitRefCommit(t, checkout.Path, "refs/heads/srt-proof"); got != gitHead(t, checkout.Path) {
		t.Fatalf("SRT branch = %s, HEAD = %s", got, gitHead(t, checkout.Path))
	}
	if out, err := newGitRunner(context.Background()).output("-C", barePath, "config", "--get", "multica.srt-mutated"); err == nil {
		t.Fatalf("SRT mutated daemon cache config: %s", out)
	}
	if out, err := newGitRunner(context.Background()).combinedOutput("-C", barePath, "fsck", "--no-dangling"); err != nil {
		t.Fatalf("cache fsck after SRT Git proof: %s: %v", out, err)
	}
}

func shortSRTTempDir(t *testing.T, purpose string) string {
	t.Helper()
	root := "/tmp"
	if runtime.GOOS == "darwin" {
		root = "/private/tmp"
	}
	dir, err := os.MkdirTemp(root, "multica-srt-checkout-"+purpose+"-")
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
