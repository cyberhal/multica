package execenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

// GrokTaskState is the daemon-owned state snapshot consumed by the Grok SRT
// adapter. The runtime receives only these projections; it cannot choose its
// home or outer/inner sandbox owner through custom environment variables.
type GrokTaskState struct {
	home string
	env  map[string]string
}

// Home returns the exact task/issue-local GROK_HOME.
func (state GrokTaskState) Home() string { return state.home }

// Env returns a copy of the managed Grok environment layer.
func (state GrokTaskState) Env() map[string]string {
	env := make(map[string]string, len(state.env))
	for key, value := range state.env {
		env[key] = value
	}
	return env
}

// PrepareGrokTaskState seeds the supported Grok generation's mutable inputs
// into an exact local home. Issue state is preferred because ACP session IDs
// are resumed across task turns; a task-only home remains valid for a fresh
// non-persistent caller.
func PrepareGrokTaskState(paths sandbox.TaskPaths, sourceHome string) (GrokTaskState, error) {
	home := paths.TaskStateDir()
	if issueHome, ok := paths.IssueStateDir(); ok {
		home = issueHome
	}
	if strings.TrimSpace(home) == "" {
		return GrokTaskState{}, errors.New("Grok task state requires an exact local home")
	}

	if strings.TrimSpace(sourceHome) == "" {
		var err error
		sourceHome, err = SharedGrokHome()
		if err != nil {
			return GrokTaskState{}, err
		}
	}
	info, err := os.Lstat(sourceHome)
	switch {
	case os.IsNotExist(err):
		// API-key-only installations may not have a shared Grok home yet. All
		// manifest entries are optional, so an empty local home is valid.
	case err != nil:
		return GrokTaskState{}, fmt.Errorf("inspect shared Grok home: %w", err)
	case info.Mode()&os.ModeSymlink != 0:
		return GrokTaskState{}, fmt.Errorf("shared Grok home %q is a symlink", sourceHome)
	case !info.IsDir():
		return GrokTaskState{}, fmt.Errorf("shared Grok home %q is not a directory", sourceHome)
	default:
		if err := seedRuntimeState(sourceHome, home, grokStateSeedManifest); err != nil {
			return GrokTaskState{}, fmt.Errorf("seed Grok task state: %w", err)
		}
	}

	return GrokTaskState{
		home: home,
		env: map[string]string{
			"GROK_HOME":     home,
			"GROK_SANDBOX":  "off",
			"GROK_LOG_FILE": filepath.Join(paths.TaskStateDir(), "grok.log"),
		},
	}, nil
}

// SharedGrokHome resolves the daemon operator's Grok state source. An
// inherited GROK_HOME is operator configuration; per-agent custom_env never
// reaches this resolver and is overwritten by GrokTaskState.Env.
func SharedGrokHome() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("GROK_HOME")); configured != "" {
		if !filepath.IsAbs(configured) {
			return "", errors.New("daemon GROK_HOME must be absolute")
		}
		return filepath.Clean(configured), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home for Grok state: %w", err)
	}
	return filepath.Join(home, ".grok"), nil
}

var grokStateSeedManifest = stateSeedManifest{entries: []stateSeedEntry{
	{sourceRelative: "auth.json", destinationRelative: "auth.json", kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	{sourceRelative: "mcp_credentials.json", destinationRelative: "mcp_credentials.json", kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	{sourceRelative: "config.toml", destinationRelative: "config.toml", kind: stateSeedFile, behavior: stateSeedWritableIfMissing, optional: true},
	{sourceRelative: "managed_config.toml", destinationRelative: "managed_config.toml", kind: stateSeedFile, behavior: stateSeedReadOnlyReplace, optional: true},
	{sourceRelative: "requirements.toml", destinationRelative: "requirements.toml", kind: stateSeedFile, behavior: stateSeedReadOnlyReplace, optional: true},
}}
