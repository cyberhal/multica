package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
	"github.com/multica-ai/multica/server/pkg/sandbox/srt"
)

type anthropicSRTLaunchSnapshotBoundaryError struct {
	provider     string
	contextCause error
}

func (err *anthropicSRTLaunchSnapshotBoundaryError) Error() string {
	return fmt.Sprintf("%s external SRT launch snapshot failed; details suppressed", err.provider)
}

func (err *anthropicSRTLaunchSnapshotBoundaryError) Unwrap() error {
	return err.contextCause
}

// sanitizeAnthropicSRTLaunchSnapshotError is the final task-facing boundary
// for snapshot preparation. The internal owners retain detailed causes for
// tests and local classification, but paths, provider output, and environment
// values cannot cross into task results or daemon failure logs.
func sanitizeAnthropicSRTLaunchSnapshotError(provider string, cause error) error {
	if cause == nil {
		return nil
	}
	if provider == "kimi" {
		return agent.SanitizeKimiExternalSRTError(
			agent.KimiExternalSRTStageSetup,
			"launch_snapshot",
			cause,
		)
	}
	switch provider {
	case "codex", "claude", "grok":
	default:
		provider = "unknown provider"
	}
	var contextCause error
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		contextCause = context.DeadlineExceeded
	case errors.Is(cause, context.Canceled):
		contextCause = context.Canceled
	}
	return &anthropicSRTLaunchSnapshotBoundaryError{provider: provider, contextCause: contextCause}
}

// anthropicSRTLaunchInput contains only values resolved before external SRT is
// selected as the launch owner. prepareAnthropicSRTLaunchSnapshot consumes it
// once and returns the closed provider/environment/launcher projection used by
// the backend; runTask must not re-resolve any of these inputs afterwards.
type anthropicSRTLaunchInput struct {
	Provider              string
	ExecutablePath        string
	CLIVersion            string
	Paths                 tasksandbox.TaskPaths
	BaseEnvironment       map[string]string
	CustomEnvironment     map[string]string
	MCPConfig             json.RawMessage
	DisabledRuntimeSkills []execenv.RuntimeSkillRefForEnv
	WorkspaceSkills       []execenv.SkillContextForEnv
}

type anthropicSRTLaunchSnapshot struct {
	installation               srt.Installation
	environment                map[string]string
	backendExecutablePath      string
	backendCLIVersion          string
	runtimeProcessLauncher     agent.RuntimeProcessLauncherSelection
	codexRuntimePolicy         agent.CodexRuntimePolicy
	codexHome                  string
	claudeRuntimePolicy        *agent.ClaudeSRTPolicy
	kimiRuntimePolicy          *agent.KimiSRTRuntimePolicy
	grokRuntimePolicy          agent.GrokRuntimePolicy
	claudeTaskState            *agent.ClaudeSRTTaskState
	claudeSettingsPath         string
	claudeManagedMCPConfigPath string
}

func (d *Daemon) prepareAnthropicSRTLaunchSnapshot(ctx context.Context, input anthropicSRTLaunchInput) (anthropicSRTLaunchSnapshot, error) {
	snapshot := anthropicSRTLaunchSnapshot{
		backendExecutablePath: input.ExecutablePath,
		backendCLIVersion:     input.CLIVersion,
		codexRuntimePolicy:    agent.NewCodexLegacyRuntimePolicy(),
	}
	managedEnvironment := execenv.TaskSandboxEnv(input.Paths)
	var kimiCapability agent.KimiSRTCapability
	var kimiStateHome string
	var grokStateHome string

	// Provider state is materialized before host SRT resolution. If a later
	// capability step fails, runTask's TaskPaths owner still removes every
	// task-local artifact while preserving issue-persistent state.
	switch input.Provider {
	case "codex":
		includeOnly := execenv.CodexShellEnvAllowlist(
			os.Environ(),
			input.BaseEnvironment,
			codexShellAuthorizedCustomEnvNames(input.CustomEnvironment),
		)
		state, err := execenv.PrepareCodexSRTState(execenv.CodexSRTStateInput{
			Paths:                       input.Paths,
			ShellEnvironmentIncludeOnly: includeOnly,
			McpConfig:                   input.MCPConfig,
			DisabledRuntimeSkills:       input.DisabledRuntimeSkills,
			WorkspaceSkills:             input.WorkspaceSkills,
		})
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("prepare Codex external-SRT state: %w", err)
		}
		layerExactManagedEnvironment(managedEnvironment, state.Environment())
		snapshot.codexHome = state.CodexHome()
	case "claude":
		sourceHome, err := os.UserHomeDir()
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("resolve Claude shared home: %w", err)
		}
		state, err := execenv.PrepareClaudeTaskState(execenv.ClaudeTaskStateInput{
			Paths:           input.Paths,
			SourceHome:      sourceHome,
			DisabledSkills:  input.DisabledRuntimeSkills,
			WorkspaceSkills: input.WorkspaceSkills,
		})
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("prepare Claude external-SRT state: %w", err)
		}
		layerExactManagedEnvironment(managedEnvironment, state.Env)
		snapshot.claudeTaskState = state.SRTTaskState
		snapshot.claudeSettingsPath = state.SettingsPath
		snapshot.claudeManagedMCPConfigPath = state.MCPConfigPath
	case "kimi":
		capability, err := agent.ProbeKimiSRTCapability(input.ExecutablePath)
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, agent.SanitizeKimiExternalSRTError(
				agent.KimiExternalSRTStageCapability,
				agent.KimiExternalSRTClassIdentityRejected,
				err,
			)
		}
		sharedHome, err := execenv.ResolveKimiSharedHome()
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, agent.SanitizeKimiExternalSRTError(
				agent.KimiExternalSRTStageState,
				agent.KimiExternalSRTClassSharedHomeUnavailable,
				err,
			)
		}
		state, err := execenv.PrepareKimiTaskState(execenv.KimiTaskStateInput{
			Paths:      input.Paths,
			SharedHome: sharedHome,
		})
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, agent.SanitizeKimiExternalSRTError(
				agent.KimiExternalSRTStageState,
				agent.KimiExternalSRTClassTaskStateUnavailable,
				err,
			)
		}
		layerExactManagedEnvironment(managedEnvironment, state.Env)
		snapshot.backendCLIVersion = capability.Version()
		kimiCapability = capability
		kimiStateHome = state.Home
	case "grok":
		state, err := execenv.PrepareGrokTaskState(input.Paths, "")
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("prepare Grok external-SRT state: %w", err)
		}
		layerExactManagedEnvironment(managedEnvironment, state.Env())
		grokStateHome = state.Home()
	default:
		return anthropicSRTLaunchSnapshot{}, fmt.Errorf("anthropic SRT does not support provider %q", input.Provider)
	}

	installation, err := d.anthropicSRTResolver().Resolve(ctx, daemonPATH())
	if err != nil {
		return anthropicSRTLaunchSnapshot{}, fmt.Errorf("resolve anthropic SRT installation: %w", err)
	}
	outerPolicy, err := srt.NewPolicy(input.Paths)
	if err != nil {
		return anthropicSRTLaunchSnapshot{}, fmt.Errorf("compile anthropic SRT policy: %w", err)
	}
	launcher, err := d.newAnthropicSRTLauncher(installation, outerPolicy)
	if err != nil {
		return anthropicSRTLaunchSnapshot{}, fmt.Errorf("construct anthropic SRT launcher: %w", err)
	}
	selection, err := agent.SelectRuntimeProcessLauncher(launcher)
	if err != nil {
		return anthropicSRTLaunchSnapshot{}, fmt.Errorf("select anthropic SRT launcher: %w", err)
	}
	switch input.Provider {
	case "codex":
		snapshot.codexRuntimePolicy, err = agent.NewCodexExternalSRTRuntimePolicy(launcher, snapshot.codexHome)
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("construct Codex external-SRT policy: %w", err)
		}
	case "claude":
		snapshot.claudeRuntimePolicy, err = agent.ProbeClaudeSRTCapability(ctx, input.ExecutablePath, input.CLIVersion)
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, fmt.Errorf("prove Claude external-SRT capability: %w", err)
		}
	case "kimi":
		snapshot.kimiRuntimePolicy, err = agent.NewKimiSRTRuntimePolicy(kimiCapability, input.ExecutablePath, kimiStateHome)
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, agent.SanitizeKimiExternalSRTError(
				agent.KimiExternalSRTStagePolicy,
				agent.KimiExternalSRTClassPolicyRejected,
				err,
			)
		}
	case "grok":
		snapshot.grokRuntimePolicy, err = agent.ProbeGrokSRTCapability(ctx, input.ExecutablePath, input.CLIVersion, grokStateHome)
		if err != nil {
			return anthropicSRTLaunchSnapshot{}, agent.SanitizeGrokExternalSRTError(agent.GrokExternalSRTStageCapabilityProbe, err)
		}
	}

	environment := cloneTaskEnvironment(input.BaseEnvironment)
	layerExactManagedEnvironment(environment, managedEnvironment)
	if err := configureAnthropicSRTDaemonEnvironment(environment, d.cfg.ServerBaseURL, d.cfg.HealthPort); err != nil {
		return anthropicSRTLaunchSnapshot{}, err
	}
	snapshot.installation = installation
	snapshot.environment = environment
	snapshot.runtimeProcessLauncher = selection
	return snapshot, nil
}

func cloneTaskEnvironment(source map[string]string) map[string]string {
	clone := make(map[string]string, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}
