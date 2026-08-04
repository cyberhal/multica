package execenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/sandbox"
)

const (
	claudeSRTSettingsFile = agent.ClaudeSRTSettingsFilename
	claudeSRTMCPFile      = agent.ClaudeSRTMCPFilename
)

// ClaudeTaskStateInput is the complete daemon-owned input for a selected
// Claude external-sandbox state projection. SourceHome is read-only seed input;
// paths and settings ownership cannot be extended by runtime configuration.
type ClaudeTaskStateInput struct {
	Paths           sandbox.TaskPaths
	SourceHome      string
	DisabledSkills  []RuntimeSkillRefForEnv
	WorkspaceSkills []SkillContextForEnv
}

// ClaudeTaskState is the immutable state/environment snapshot consumed by the
// Claude adapter. ConfigDir is issue-persistent when TaskPaths provides one;
// settings and managed MCP artifacts stay in the non-writable ControlDir.
type ClaudeTaskState struct {
	ConfigDir     string
	SettingsPath  string
	MCPConfigPath string
	Env           map[string]string
	SRTTaskState  *agent.ClaudeSRTTaskState
}

func claudeStateSeed() stateSeedManifest {
	return stateSeedManifest{entries: []stateSeedEntry{
		{
			sourceRelative:      filepath.Join(".claude", ".credentials.json"),
			destinationRelative: ".credentials.json",
			kind:                stateSeedFile,
			behavior:            stateSeedWritableIfMissing,
			optional:            true,
		},
		{
			sourceRelative:      ".claude.json",
			destinationRelative: ".claude.json",
			kind:                stateSeedFile,
			behavior:            stateSeedWritableIfMissing,
			optional:            true,
		},
	}}
}

// PrepareClaudeTaskState seeds the minimum mutable Claude authentication and
// client-state files into an exact task/issue root, then writes the daemon-owned
// settings policy into ControlDir. Shared Claude state is copied, never linked.
func PrepareClaudeTaskState(input ClaudeTaskStateInput) (ClaudeTaskState, error) {
	if input.Paths.TaskStateDir() == "" || input.Paths.ControlDir() == "" {
		return ClaudeTaskState{}, errors.New("Claude task state requires materialized sandbox paths")
	}
	configDir := input.Paths.TaskStateDir()
	if issueDir, ok := input.Paths.IssueStateDir(); ok {
		configDir = issueDir
	}
	if err := seedRuntimeState(input.SourceHome, configDir, claudeStateSeed()); err != nil {
		return ClaudeTaskState{}, fmt.Errorf("seed Claude task state: %w", err)
	}

	settings := map[string]any{
		// Anthropic SRT is the sole OS sandbox owner. Claude's runtime-native
		// sandbox must remain disabled even when another settings source enabled it.
		"sandbox": map[string]any{"enabled": false},
	}
	if skillSettings, ok := claudeSkillSettingsPayload(input.DisabledSkills, input.WorkspaceSkills); ok {
		for key, value := range skillSettings {
			settings[key] = value
		}
	}
	settingsData, err := json.Marshal(settings)
	if err != nil {
		return ClaudeTaskState{}, fmt.Errorf("marshal Claude SRT settings: %w", err)
	}
	settingsPath := filepath.Join(input.Paths.ControlDir(), claudeSRTSettingsFile)
	if err := writeClaudeControlFile(settingsPath, settingsData); err != nil {
		return ClaudeTaskState{}, fmt.Errorf("write Claude SRT settings: %w", err)
	}

	env := TaskSandboxEnv(input.Paths)
	env["CLAUDE_CONFIG_DIR"] = configDir
	env["IS_SANDBOX"] = "1"
	// Claude Code 2.1.212 treats this as the explicit native-sandbox opt-in.
	// Pin it off in addition to the immutable settings value above.
	env["CLAUDE_CODE_FORCE_SANDBOX"] = "0"
	mcpConfigPath := filepath.Join(input.Paths.ControlDir(), claudeSRTMCPFile)
	srtTaskState, err := agent.NewClaudeSRTTaskState(input.Paths, configDir, settingsPath, mcpConfigPath)
	if err != nil {
		return ClaudeTaskState{}, fmt.Errorf("bind Claude SRT task state: %w", err)
	}
	return ClaudeTaskState{
		ConfigDir:     configDir,
		SettingsPath:  settingsPath,
		MCPConfigPath: mcpConfigPath,
		Env:           env,
		SRTTaskState:  srtTaskState,
	}, nil
}

func writeClaudeControlFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	return errors.Join(writeErr, closeErr)
}
