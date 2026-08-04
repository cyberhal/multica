package execenv

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

func TestPrepareTaskSandboxPathsFreshAndReuse(t *testing.T) {
	for _, local := range []bool{false, true} {
		name := "managed"
		if local {
			name = "local_directory"
		}
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "task-env")
			workDir := filepath.Join(root, "workdir")
			if local {
				workDir = filepath.Join(base, "user-parent", "checkout")
			}
			issueStorage := filepath.Join(base, "issue-storage")
			for _, dir := range []string{root, workDir, issueStorage} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			input := TaskSandboxPathInput{
				RootDir: root, WorkDir: workDir, Provider: "claude",
				IssueStateStorageRoot: issueStorage, PersistIssueState: true,
				Profile: "work", WorkspaceID: "workspace-1", AgentID: "agent-1", IssueID: "issue-1",
			}
			first, err := PrepareTaskSandboxPaths(input)
			if err != nil {
				t.Fatal(err)
			}
			issueState, ok := first.IssueStateDir()
			if !ok {
				t.Fatal("persistent task did not receive issue state")
			}
			if first.WorkDir() != mustCanonicalDirectory(t, workDir) {
				t.Fatalf("WorkDir = %q, want exact resolved cwd %q", first.WorkDir(), workDir)
			}
			wantWritable := []string{first.WorkDir(), first.TaskHome(), first.TaskTemp(), first.TaskStateDir(), issueState}
			if !reflect.DeepEqual(first.WritableRoots(), wantWritable) {
				t.Fatalf("WritableRoots() = %#v, want %#v", first.WritableRoots(), wantWritable)
			}
			for _, forbidden := range []string{mustCanonicalDirectory(t, root), first.ControlDir(), mustCanonicalDirectory(t, filepath.Dir(workDir))} {
				if slicesContainPath(first.WritableRoots(), forbidden) {
					t.Fatalf("WritableRoots() unexpectedly contains %q", forbidden)
				}
			}
			for _, dir := range []string{first.TaskHome(), first.TaskTemp(), first.ControlDir(), first.TaskStateDir(), issueState} {
				info, err := os.Stat(dir)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != 0o700 {
					t.Fatalf("mode(%s) = %#o, want 0700", dir, got)
				}
			}

			workSentinel := filepath.Join(workDir, "user-file")
			issueSentinel := filepath.Join(issueState, "resume-state")
			for _, file := range []string{
				workSentinel,
				filepath.Join(first.TaskHome(), "task-home-write"),
				filepath.Join(first.TaskTemp(), "task-temp-write"),
				filepath.Join(first.ControlDir(), "control-write"),
				filepath.Join(first.TaskStateDir(), "task-state-write"),
				issueSentinel,
			} {
				if err := os.WriteFile(file, []byte("sentinel"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			second, err := PrepareTaskSandboxPaths(input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(taskPathSnapshot(first), taskPathSnapshot(second)) {
				t.Fatalf("reuse changed path snapshot: first=%#v second=%#v", taskPathSnapshot(first), taskPathSnapshot(second))
			}
			for _, preserved := range []string{workSentinel, issueSentinel} {
				if _, err := os.Stat(preserved); err != nil {
					t.Fatalf("reuse removed persistent path %s: %v", preserved, err)
				}
			}
			for _, refreshed := range []string{
				filepath.Join(first.TaskHome(), "task-home-write"),
				filepath.Join(first.TaskTemp(), "task-temp-write"),
				filepath.Join(first.ControlDir(), "control-write"),
				filepath.Join(first.TaskStateDir(), "task-state-write"),
			} {
				if _, err := os.Lstat(refreshed); !os.IsNotExist(err) {
					t.Fatalf("reuse did not refresh task-local path %s: %v", refreshed, err)
				}
			}

			controlArtifact := filepath.Join(second.ControlDir(), "launch.json")
			if err := os.WriteFile(controlArtifact, []byte("immutable"), 0o400); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(second.ControlDir(), 0o500); err != nil {
				t.Fatal(err)
			}
			if err := CleanupTaskSandboxPaths(second); err != nil {
				t.Fatal(err)
			}
			for _, removed := range []string{second.TaskHome(), second.TaskTemp(), second.ControlDir(), second.TaskStateDir()} {
				if _, err := os.Lstat(removed); !os.IsNotExist(err) {
					t.Fatalf("cleanup retained %s: %v", removed, err)
				}
			}
			if _, err := os.Stat(issueSentinel); err != nil {
				t.Fatalf("cleanup removed issue state: %v", err)
			}
			if _, err := os.Stat(workSentinel); err != nil {
				t.Fatalf("cleanup touched WorkDir: %v", err)
			}
		})
	}
}

func TestPrepareTaskSandboxPathsWithoutIssueState(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "workdir")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{RootDir: root, WorkDir: work, Provider: "kimi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paths.IssueStateDir(); ok {
		t.Fatal("IssueStateDir unexpectedly present")
	}
	if len(paths.WritableRoots()) != 4 {
		t.Fatalf("WritableRoots() = %#v", paths.WritableRoots())
	}
}

func TestPrepareTaskSandboxPathsCleansTaskLocalRootsAfterMaterializationFailure(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "workdir")
	storage := filepath.Join(base, "issue-storage")
	for _, dir := range []string{work, storage} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	workSentinel := filepath.Join(work, "keep")
	if err := os.WriteFile(workSentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	input := TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "claude",
		PersistIssueState: true, IssueStateStorageRoot: storage,
		Profile: "default", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
	}
	wantErr := errors.New("injected task HOME failure")
	_, err := prepareTaskSandboxPaths(input, func(string, *slog.Logger) error { return wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("prepareTaskSandboxPaths() error = %v, want %v", err, wantErr)
	}
	taskTemp, tempErr := taskTempPathForEnvRoot(root)
	if tempErr != nil {
		t.Fatal(tempErr)
	}
	for _, removed := range []string{
		filepath.Join(root, taskSandboxHomeDirName),
		taskTemp,
		filepath.Join(root, taskSandboxControlDirName),
		filepath.Join(root, taskSandboxStatePrefix+"claude"),
	} {
		if _, statErr := os.Lstat(removed); !os.IsNotExist(statErr) {
			t.Fatalf("partial preparation retained %q: %v", removed, statErr)
		}
	}
	if _, statErr := os.Stat(workSentinel); statErr != nil {
		t.Fatalf("partial cleanup touched workdir: %v", statErr)
	}
}

func TestEnsureTaskSandboxIssueStorageRootCreatesAndRejectsUnsafeLeaf(t *testing.T) {
	t.Run("create and reuse", func(t *testing.T) {
		root := t.TempDir()
		first, err := EnsureTaskSandboxIssueStorageRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		second, err := EnsureTaskSandboxIssueStorageRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		canonicalRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		if first != second || filepath.Dir(first) != canonicalRoot {
			t.Fatalf("storage roots = %q / %q, want exact child of %q", first, second, root)
		}
		info, err := os.Stat(first)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("storage mode = %o, want 700", info.Mode().Perm())
		}
	})

	t.Run("symlink", func(t *testing.T) {
		root := t.TempDir()
		external := t.TempDir()
		if err := os.Symlink(external, filepath.Join(root, TaskSandboxIssueStoreName)); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureTaskSandboxIssueStorageRoot(root); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("error = %v, want symlink rejection", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, TaskSandboxIssueStoreName), []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureTaskSandboxIssueStorageRoot(root); err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("error = %v, want file rejection", err)
		}
	})
}

func TestEnsureTaskSandboxIssueStorageRootConcurrentFirstUse(t *testing.T) {
	root := t.TempDir()
	const callers = 32
	results := make(chan string, callers)
	errs := make(chan error, callers)
	var start sync.WaitGroup
	start.Add(1)
	var calls sync.WaitGroup
	for range callers {
		calls.Add(1)
		go func() {
			defer calls.Done()
			start.Wait()
			path, err := EnsureTaskSandboxIssueStorageRoot(root)
			if err != nil {
				errs <- err
				return
			}
			results <- path
		}()
	}
	start.Done()
	calls.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent EnsureTaskSandboxIssueStorageRoot: %v", err)
	}
	want := mustCanonicalDirectory(t, filepath.Join(root, TaskSandboxIssueStoreName))
	count := 0
	for got := range results {
		count++
		if got != want {
			t.Errorf("storage root = %q, want %q", got, want)
		}
	}
	if count != callers {
		t.Fatalf("successful callers = %d, want %d", count, callers)
	}
}

func TestPrepareTaskSandboxPathsKeysIssueStateByDaemonIdentity(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "workdir")
	storage := filepath.Join(base, "issue-storage")
	for _, dir := range []string{work, storage} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	baseInput := TaskSandboxPathInput{
		RootDir: root, WorkDir: work, Provider: "claude", PersistIssueState: true,
		IssueStateStorageRoot: storage, Profile: "profile", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
	}
	issuePath := func(input TaskSandboxPathInput) string {
		t.Helper()
		paths, err := PrepareTaskSandboxPaths(input)
		if err != nil {
			t.Fatal(err)
		}
		path, ok := paths.IssueStateDir()
		if !ok {
			t.Fatal("IssueStateDir missing")
		}
		return path
	}
	original := issuePath(baseInput)
	variants := []TaskSandboxPathInput{baseInput, baseInput, baseInput, baseInput, baseInput}
	variants[0].Profile = "other-profile"
	variants[1].WorkspaceID = "other-workspace"
	variants[2].AgentID = "other-agent"
	variants[3].IssueID = "other-issue"
	variants[4].Provider = "kimi"
	for _, variant := range variants {
		if got := issuePath(variant); got == original {
			t.Fatalf("identity change reused issue state %q", got)
		}
	}
	emptyDefault := baseInput
	emptyDefault.Profile = ""
	explicitDefault := baseInput
	explicitDefault.Profile = "default"
	if got, want := issuePath(emptyDefault), issuePath(explicitDefault); got != want {
		t.Fatalf("empty/default profile identity drifted: %q != %q", got, want)
	}
}

func TestPrepareTaskSandboxPathsRejectsRootDrift(t *testing.T) {
	newFixture := func(t *testing.T) TaskSandboxPathInput {
		t.Helper()
		base := t.TempDir()
		root := filepath.Join(base, "env")
		work := filepath.Join(root, "workdir")
		issueStorage := filepath.Join(base, "issue-storage")
		for _, dir := range []string{work, issueStorage} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return TaskSandboxPathInput{
			RootDir: root, WorkDir: work, Provider: "grok",
			IssueStateStorageRoot: issueStorage, PersistIssueState: true,
			Profile: "default", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
		}
	}

	t.Run("task home symlink", func(t *testing.T) {
		input := newFixture(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(input.RootDir, taskSandboxHomeDirName)); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
	})

	t.Run("filesystem root before refresh", func(t *testing.T) {
		input := newFixture(t)
		input.RootDir = filepath.VolumeName(input.RootDir) + string(filepath.Separator)
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "filesystem root") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
	})

	t.Run("task temp symlink", func(t *testing.T) {
		input := newFixture(t)
		paths, err := PrepareTaskSandboxPaths(input)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(paths.TaskTemp()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), paths.TaskTemp()); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
	})

	t.Run("issue state escape", func(t *testing.T) {
		input := newFixture(t)
		paths, err := PrepareTaskSandboxPaths(input)
		if err != nil {
			t.Fatal(err)
		}
		issue, _ := paths.IssueStateDir()
		if err := os.RemoveAll(issue); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, issue); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
	})

	t.Run("invalid issue identity does not refresh task roots", func(t *testing.T) {
		input := newFixture(t)
		paths, err := PrepareTaskSandboxPaths(input)
		if err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(paths.TaskHome(), "keep-on-preflight-error")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		input.IssueID = ""
		if _, err := PrepareTaskSandboxPaths(input); err == nil {
			t.Fatal("missing issue identity was accepted")
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Fatalf("preflight failure refreshed task roots: %v", err)
		}
	})

	t.Run("workdir overlap does not delete workdir", func(t *testing.T) {
		input := newFixture(t)
		input.WorkDir = filepath.Join(input.RootDir, taskSandboxHomeDirName)
		if err := os.Mkdir(input.WorkDir, 0o700); err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(input.WorkDir, "user-file")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Fatalf("overlapping WorkDir was deleted before rejection: %v", err)
		}
	})

	t.Run("issue storage inside task root", func(t *testing.T) {
		input := newFixture(t)
		input.IssueStateStorageRoot = filepath.Join(input.RootDir, "persistent")
		if err := os.Mkdir(input.IssueStateStorageRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
	})

	t.Run("issue root collides with task root", func(t *testing.T) {
		base := t.TempDir()
		storage := filepath.Join(base, "state-storage")
		work := filepath.Join(base, "local-workdir")
		for _, dir := range []string{storage, work} {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		input := TaskSandboxPathInput{
			WorkDir: work, Provider: "grok", PersistIssueState: true, IssueStateStorageRoot: storage,
			Profile: "default", WorkspaceID: "workspace", AgentID: "agent", IssueID: "issue",
		}
		key, err := issueStateKey(input, input.Provider)
		if err != nil {
			t.Fatal(err)
		}
		input.RootDir = filepath.Join(storage, taskSandboxIssuePrefix+input.Provider+"-"+key)
		if err := os.Mkdir(input.RootDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareTaskSandboxPaths(input); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("PrepareTaskSandboxPaths() error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(input.RootDir, taskSandboxHomeDirName)); !os.IsNotExist(err) {
			t.Fatalf("collision created task roots before rejection: %v", err)
		}
	})
}

func TestTaskSandboxEnvOwnsHomeAndTemp(t *testing.T) {
	paths := mustPrepareTaskSandboxPaths(t)
	env := TaskSandboxEnv(paths)
	want := map[string]string{
		"HOME": paths.TaskHome(), "XDG_CACHE_HOME": filepath.Join(paths.TaskHome(), ".cache"),
		"XDG_CONFIG_HOME":  filepath.Join(paths.TaskHome(), ".config"),
		"XDG_DATA_HOME":    filepath.Join(paths.TaskHome(), ".local", "share"),
		"XDG_STATE_HOME":   filepath.Join(paths.TaskHome(), ".local", "state"),
		"XDG_RUNTIME_DIR":  paths.TaskTemp(),
		"npm_config_cache": filepath.Join(paths.TaskHome(), ".npm"),
		"TMPDIR":           paths.TaskTemp(), "TMP": paths.TaskTemp(), "TEMP": paths.TaskTemp(),
		"CLAUDE_CODE_TMPDIR": paths.TaskTemp(),
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("TaskSandboxEnv() = %#v, want %#v", env, want)
	}
	for key := range want {
		if !IsManagedTaskEnvironmentKey(key) || !IsManagedTaskEnvironmentKey(strings.ToLower(key)) {
			t.Fatalf("managed task environment key %q was not reserved case-insensitively", key)
		}
	}
	if IsManagedTaskEnvironmentKey("ANTHROPIC_API_KEY") {
		t.Fatal("unrelated credential key was reserved")
	}
}

func TestTaskHomeCredentialSymlinkTargetIsNotWritable(t *testing.T) {
	paths := mustPrepareTaskSandboxPaths(t)
	realHome := t.TempDir()
	target := filepath.Join(realHome, "credential")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(paths.TaskHome(), "credential-link")); err != nil {
		t.Fatal(err)
	}
	if slicesContainPath(paths.WritableRoots(), target) || slicesContainPath(paths.WritableRoots(), realHome) {
		t.Fatalf("credential target leaked into writable roots: %#v", paths.WritableRoots())
	}
}

func mustPrepareTaskSandboxPaths(t *testing.T) sandbox.TaskPaths {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "env")
	work := filepath.Join(root, "workdir")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := PrepareTaskSandboxPaths(TaskSandboxPathInput{RootDir: root, WorkDir: work, Provider: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func taskPathSnapshot(paths interface {
	WorkDir() string
	TaskHome() string
	TaskTemp() string
	ControlDir() string
	TaskStateDir() string
	IssueStateDir() (string, bool)
}) []string {
	issue, _ := paths.IssueStateDir()
	return []string{paths.WorkDir(), paths.TaskHome(), paths.TaskTemp(), paths.ControlDir(), paths.TaskStateDir(), issue}
}

func mustCanonicalDirectory(t *testing.T, path string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func slicesContainPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}
