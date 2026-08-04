package execenv

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

const (
	taskSandboxHomeDirName    = "home"
	taskSandboxControlDirName = "sandbox-control"
	// TaskSandboxIssueStoreName is a daemon-owned namespace, not a workspace.
	// The daemon GC and disk-usage scanner must treat it separately from task
	// environment directories.
	TaskSandboxIssueStoreName = ".sandbox-state"
	taskSandboxStatePrefix    = "runtime-state-"
	taskSandboxIssuePrefix    = "sandbox-issue-"
	taskSandboxTempPrefix     = "multica-task-"
)

// EnsureTaskSandboxIssueStorageRoot creates or validates the daemon-owned
// persistent state namespace beside task environments. It never follows a
// caller-created leaf symlink and returns the canonical exact directory that
// PrepareTaskSandboxPaths may use as IssueStateStorageRoot.
func EnsureTaskSandboxIssueStorageRoot(workspacesRoot string) (string, error) {
	root, err := canonicalOwnedDirectory("workspaces root", workspacesRoot)
	if err != nil {
		return "", err
	}
	storage := filepath.Join(root, TaskSandboxIssueStoreName)
	info, err := os.Lstat(storage)
	if os.IsNotExist(err) {
		if mkdirErr := os.Mkdir(storage, 0o700); mkdirErr != nil && !os.IsExist(mkdirErr) {
			return "", fmt.Errorf("create sandbox issue state storage: %w", mkdirErr)
		}
		// A concurrent first task may have won the mkdir race. Always inspect
		// the published path again so EEXIST never bypasses the symlink, type,
		// ownership, or canonical-path checks below.
		info, err = os.Lstat(storage)
	}
	switch {
	case err != nil:
		return "", fmt.Errorf("stat sandbox issue state storage: %w", err)
	case info.Mode()&os.ModeSymlink != 0:
		return "", errors.New("sandbox issue state storage is a symlink")
	case !info.IsDir():
		return "", errors.New("sandbox issue state storage is not a directory")
	}
	storage, err = canonicalOwnedDirectory("issue state storage root", storage)
	if err != nil {
		return "", err
	}
	if filepath.Dir(storage) != root {
		return "", errors.New("sandbox issue state storage escaped the workspaces root")
	}
	if err := os.Chmod(storage, 0o700); err != nil {
		return "", fmt.Errorf("secure sandbox issue state storage: %w", err)
	}
	return storage, nil
}

// TaskSandboxPathInput is the complete daemon-owned identity and storage input
// needed to materialize one provider-neutral task sandbox projection.
// IssueStateStorageRoot is required only when PersistIssueState is true.
type TaskSandboxPathInput struct {
	RootDir     string
	WorkDir     string
	Provider    string
	Logger      *slog.Logger
	Profile     string
	WorkspaceID string
	AgentID     string
	IssueID     string

	PersistIssueState     bool
	IssueStateStorageRoot string
}

// PrepareTaskSandboxPaths refreshes task-local roots and preserves only the
// explicitly requested issue root. It never grants RootDir or a WorkDir
// parent, and it fails closed when an existing owned slot changes type,
// ownership, or becomes a symlink.
func PrepareTaskSandboxPaths(input TaskSandboxPathInput) (sandbox.TaskPaths, error) {
	return prepareTaskSandboxPaths(input, prepareTaskHome)
}

func prepareTaskSandboxPaths(input TaskSandboxPathInput, prepareHome func(string, *slog.Logger) error) (paths sandbox.TaskPaths, returnErr error) {
	root, err := canonicalOwnedDirectory("task environment root", input.RootDir)
	if err != nil {
		return sandbox.TaskPaths{}, err
	}
	provider, err := canonicalProviderName(input.Provider)
	if err != nil {
		return sandbox.TaskPaths{}, err
	}
	workDir, err := canonicalOwnedDirectory("task workdir", input.WorkDir)
	if err != nil {
		return sandbox.TaskPaths{}, err
	}

	taskHome := filepath.Join(root, taskSandboxHomeDirName)
	controlDir := filepath.Join(root, taskSandboxControlDirName)
	taskStateDir := filepath.Join(root, taskSandboxStatePrefix+provider)
	taskTemp, err := taskTempPathForEnvRoot(root)
	if err != nil {
		return sandbox.TaskPaths{}, err
	}

	issueStateDir, err := taskSandboxIssueStatePath(root, provider, input)
	if err != nil {
		return sandbox.TaskPaths{}, err
	}

	rootSlots := []struct{ label, path string }{
		{label: "task HOME", path: taskHome},
		{label: "task temp", path: taskTemp},
		{label: "sandbox control", path: controlDir},
		{label: "provider task state", path: taskStateDir},
	}
	if issueStateDir != "" {
		rootSlots = append(rootSlots, struct{ label, path string }{label: "provider issue state", path: issueStateDir})
	}
	for _, item := range rootSlots {
		if err := preflightTaskSandboxSlot(workDir, item.label, item.path); err != nil {
			return sandbox.TaskPaths{}, err
		}
	}
	for leftIndex, left := range rootSlots {
		for _, right := range rootSlots[leftIndex+1:] {
			if lexicalPathsOverlap(left.path, right.path) {
				return sandbox.TaskPaths{}, fmt.Errorf("sandbox %s %q overlaps %s %q", left.label, left.path, right.label, right.path)
			}
		}
	}
	cleanupOnError := true
	defer func() {
		if returnErr == nil || !cleanupOnError {
			return
		}
		paths = sandbox.TaskPaths{}
		if cleanupErr := cleanupTaskSandboxLocalDirectories(taskHome, taskTemp, controlDir, taskStateDir); cleanupErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("clean up partially prepared sandbox task paths: %w", cleanupErr))
		}
	}()
	for _, item := range []struct{ label, path string }{
		{label: "task HOME", path: taskHome},
		{label: "task temp", path: taskTemp},
		{label: "sandbox control", path: controlDir},
		{label: "provider task state", path: taskStateDir},
	} {
		if err := refreshOwnedDirectory(item.label, item.path); err != nil {
			return sandbox.TaskPaths{}, err
		}
	}
	if err := prepareHome(taskHome, input.Logger); err != nil {
		return sandbox.TaskPaths{}, fmt.Errorf("prepare sandbox task HOME: %w", err)
	}

	if issueStateDir != "" {
		if err := ensureOwnedDirectory("provider issue state", issueStateDir); err != nil {
			return sandbox.TaskPaths{}, err
		}
		now := time.Now()
		if err := os.Chtimes(issueStateDir, now, now); err != nil {
			return sandbox.TaskPaths{}, fmt.Errorf("refresh provider issue state activity: %w", err)
		}
	}

	paths, returnErr = sandbox.NewTaskPaths(sandbox.TaskPathInput{
		WorkDir: workDir, TaskHome: taskHome, TaskTemp: taskTemp,
		ControlDir: controlDir, TaskStateDir: taskStateDir, IssueStateDir: issueStateDir,
	})
	if returnErr == nil {
		cleanupOnError = false
	}
	return paths, returnErr
}

// TaskSandboxIssueStatePath resolves the exact persistent state path without
// creating or refreshing the leaf. The daemon uses it to acquire the GC active
// guard before PrepareTaskSandboxPaths can touch resume state.
func TaskSandboxIssueStatePath(input TaskSandboxPathInput) (string, error) {
	root, err := canonicalOwnedDirectory("task environment root", input.RootDir)
	if err != nil {
		return "", err
	}
	provider, err := canonicalProviderName(input.Provider)
	if err != nil {
		return "", err
	}
	return taskSandboxIssueStatePath(root, provider, input)
}

func taskSandboxIssueStatePath(root, provider string, input TaskSandboxPathInput) (string, error) {
	if !input.PersistIssueState {
		return "", nil
	}
	storage, err := canonicalOwnedDirectory("issue state storage root", input.IssueStateStorageRoot)
	if err != nil {
		return "", err
	}
	if isPathUnder(root, storage) {
		return "", errors.New("sandbox issue state storage must be outside the task environment root")
	}
	key, err := issueStateKey(input, provider)
	if err != nil {
		return "", err
	}
	return filepath.Join(storage, taskSandboxIssuePrefix+provider+"-"+key), nil
}

// IsTaskSandboxIssueStateDirName recognizes only directories created by
// PrepareTaskSandboxPaths. It lets the daemon's bounded state GC ignore any
// unrelated or operator-owned entry in the reserved namespace.
func IsTaskSandboxIssueStateDirName(name string) bool {
	return strings.HasPrefix(name, taskSandboxIssuePrefix)
}

func preflightTaskSandboxSlot(workDir, label, path string) error {
	if lexicalPathsOverlap(workDir, path) {
		return fmt.Errorf("sandbox %s %q overlaps task workdir %q", label, path, workDir)
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat sandbox %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("sandbox %s %q is a symlink", label, path)
	}
	if !info.IsDir() {
		return fmt.Errorf("sandbox %s %q is not a directory", label, path)
	}
	canonical, err := canonicalOwnedDirectory(label, path)
	if err != nil {
		return err
	}
	overlap, err := existingDirectoriesOverlap(workDir, canonical)
	if err != nil {
		return fmt.Errorf("compare sandbox %s to task workdir: %w", label, err)
	}
	if overlap {
		return fmt.Errorf("sandbox %s %q aliases or overlaps task workdir %q", label, canonical, workDir)
	}
	return nil
}

func lexicalPathsOverlap(left, right string) bool {
	return isPathUnder(left, right) || isPathUnder(right, left)
}

// CleanupTaskSandboxPaths removes every task-local sandbox root. WorkDir stays
// under the existing environment lifecycle, and issue-persistent state is
// never touched.
func CleanupTaskSandboxPaths(paths sandbox.TaskPaths) error {
	return cleanupTaskSandboxLocalDirectories(paths.TaskHome(), paths.TaskTemp(), paths.ControlDir(), paths.TaskStateDir())
}

func cleanupTaskSandboxLocalDirectories(taskHome, taskTemp, controlDir, taskStateDir string) error {
	var errs []error
	for _, item := range []struct{ label, path string }{
		{label: "task HOME", path: taskHome},
		{label: "task temp", path: taskTemp},
		{label: "sandbox control", path: controlDir},
		{label: "provider task state", path: taskStateDir},
	} {
		if err := removeOwnedDirectory(item.label, item.path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func canonicalProviderName(provider string) (string, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" || provider != strings.ToLower(provider) || len(provider) > 64 {
		return "", errors.New("sandbox provider must be a lowercase filesystem-safe name")
	}
	for index, char := range provider {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || index > 0 && (char == '-' || char == '_') {
			continue
		}
		return "", errors.New("sandbox provider must be a lowercase filesystem-safe name")
	}
	return provider, nil
}

func issueStateKey(input TaskSandboxPathInput, provider string) (string, error) {
	identity := []struct{ name, value string }{
		{name: "workspace ID", value: input.WorkspaceID},
		{name: "agent ID", value: input.AgentID},
		{name: "issue ID", value: input.IssueID},
	}
	for _, field := range identity {
		if strings.TrimSpace(field.value) == "" {
			return "", fmt.Errorf("sandbox %s is required for issue-persistent state", field.name)
		}
	}
	hash := sha256.New()
	profile := strings.TrimSpace(input.Profile)
	if profile == "" {
		profile = "default"
	}
	for _, value := range []string{profile, input.WorkspaceID, input.AgentID, input.IssueID, provider} {
		_, _ = io.WriteString(hash, value)
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))[:24], nil
}

func taskTempPathForEnvRoot(envRoot string) (string, error) {
	root, err := canonicalOwnedDirectory("task environment root", envRoot)
	if err != nil {
		return "", err
	}
	tempBase := taskSandboxTempBaseDir()
	canonicalBase, err := filepath.EvalSymlinks(tempBase)
	if err != nil {
		return "", fmt.Errorf("resolve sandbox temp root: %w", err)
	}
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(canonicalBase, taskSandboxTempPrefix+hex.EncodeToString(sum[:])[:20]), nil
}

func taskSandboxTempBaseDir() string {
	if os.PathSeparator == '/' {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			return "/tmp"
		}
	}
	return os.TempDir()
}

func canonicalOwnedDirectory(label, path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("sandbox %s must be an absolute existing directory", label)
	}
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return "", fmt.Errorf("sandbox %s must not be a filesystem root", label)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("stat sandbox %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("sandbox %s %q is a symlink", label, clean)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("sandbox %s %q is not a directory", label, clean)
	}
	if err := requireCurrentProcessOwner(info); err != nil {
		return "", fmt.Errorf("sandbox %s %q: %w", label, clean, err)
	}
	canonical, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve sandbox %s: %w", label, err)
	}
	if filepath.Dir(canonical) == canonical {
		return "", fmt.Errorf("sandbox %s must not be a filesystem root", label)
	}
	return filepath.Clean(canonical), nil
}

func refreshOwnedDirectory(label, path string) error {
	if err := removeOwnedDirectory(label, path); err != nil {
		return err
	}
	return createOwnedDirectory(label, path)
}

func ensureOwnedDirectory(label, path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return createOwnedDirectory(label, path)
	} else if err != nil {
		return fmt.Errorf("stat sandbox %s: %w", label, err)
	}
	_, err := canonicalOwnedDirectory(label, path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("secure sandbox %s: %w", label, err)
	}
	return nil
}

func createOwnedDirectory(label, path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return fmt.Errorf("create sandbox %s: %w", label, err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("secure sandbox %s: %w", label, err)
	}
	if _, err := canonicalOwnedDirectory(label, path); err != nil {
		return err
	}
	return nil
}

func removeOwnedDirectory(label, path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat sandbox %s: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("sandbox %s %q is a symlink", label, path)
	}
	if !info.IsDir() {
		return fmt.Errorf("sandbox %s %q is not a directory", label, path)
	}
	if err := requireCurrentProcessOwner(info); err != nil {
		return fmt.Errorf("sandbox %s %q: %w", label, path, err)
	}
	if err := makeOwnedTreeRemovable(path); err != nil {
		return fmt.Errorf("prepare sandbox %s for removal: %w", label, err)
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove sandbox %s: %w", label, err)
	}
	return nil
}

func makeOwnedTreeRemovable(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if err := requireCurrentProcessOwner(info); err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := makeOwnedTreeRemovable(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
