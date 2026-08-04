package daemon

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

func (d *Daemon) prepareAnthropicSRTTaskPaths(task Task, provider, agentID string, env *execenv.Environment, logger *slog.Logger) (tasksandbox.TaskPaths, func(), error) {
	if env == nil {
		return tasksandbox.TaskPaths{}, nil, fmt.Errorf("prepare anthropic SRT task paths: execution environment is missing")
	}
	persistIssueState := strings.TrimSpace(task.IssueID) != "" && strings.TrimSpace(agentID) != ""
	input := execenv.TaskSandboxPathInput{
		RootDir:           env.RootDir,
		WorkDir:           env.WorkDir,
		Provider:          provider,
		Logger:            logger,
		Profile:           d.cfg.Profile,
		WorkspaceID:       task.WorkspaceID,
		AgentID:           agentID,
		IssueID:           task.IssueID,
		PersistIssueState: persistIssueState,
	}
	var releaseIssueState func()
	if persistIssueState {
		// Hold the same lock used by GC reservations while publishing the exact
		// state path as active. An already-running deletion finishes first; a new
		// deletion cannot enter between path resolution and the active mark.
		d.activeEnvRootsMu.Lock()
		d.ensureActiveEnvRootStateLocked()
		issueStorage, err := execenv.EnsureTaskSandboxIssueStorageRoot(d.cfg.WorkspacesRoot)
		if err != nil {
			d.activeEnvRootsMu.Unlock()
			return tasksandbox.TaskPaths{}, nil, fmt.Errorf("prepare anthropic SRT issue state storage: %w", err)
		}
		input.IssueStateStorageRoot = issueStorage
		issueStatePath, err := execenv.TaskSandboxIssueStatePath(input)
		if err != nil {
			d.activeEnvRootsMu.Unlock()
			return tasksandbox.TaskPaths{}, nil, fmt.Errorf("resolve anthropic SRT issue state path: %w", err)
		}
		for d.deletingEnvRoots[issueStatePath] {
			d.activeEnvRootsCond.Wait()
		}
		d.activeEnvRoots[issueStatePath]++
		d.activeEnvRootsMu.Unlock()
		releaseIssueState = func() { d.unmarkActiveEnvRoot(issueStatePath) }
	}
	paths, err := execenv.PrepareTaskSandboxPaths(input)
	if err != nil {
		if releaseIssueState != nil {
			releaseIssueState()
		}
		return tasksandbox.TaskPaths{}, nil, fmt.Errorf("prepare anthropic SRT task paths: %w", err)
	}
	return paths, releaseIssueState, nil
}
