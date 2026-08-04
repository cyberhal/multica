package daemon

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

func prepareAnthropicSRTTaskPaths(cfg Config, task Task, provider, agentID string, env *execenv.Environment, logger *slog.Logger) (tasksandbox.TaskPaths, error) {
	if env == nil {
		return tasksandbox.TaskPaths{}, fmt.Errorf("prepare anthropic SRT task paths: execution environment is missing")
	}
	persistIssueState := strings.TrimSpace(task.IssueID) != "" && strings.TrimSpace(agentID) != ""
	issueStorage := ""
	if persistIssueState {
		var err error
		issueStorage, err = execenv.EnsureTaskSandboxIssueStorageRoot(cfg.WorkspacesRoot)
		if err != nil {
			return tasksandbox.TaskPaths{}, fmt.Errorf("prepare anthropic SRT issue state storage: %w", err)
		}
	}
	paths, err := execenv.PrepareTaskSandboxPaths(execenv.TaskSandboxPathInput{
		RootDir:               env.RootDir,
		WorkDir:               env.WorkDir,
		Provider:              provider,
		Logger:                logger,
		Profile:               cfg.Profile,
		WorkspaceID:           task.WorkspaceID,
		AgentID:               agentID,
		IssueID:               task.IssueID,
		PersistIssueState:     persistIssueState,
		IssueStateStorageRoot: issueStorage,
	})
	if err != nil {
		return tasksandbox.TaskPaths{}, fmt.Errorf("prepare anthropic SRT task paths: %w", err)
	}
	return paths, nil
}
