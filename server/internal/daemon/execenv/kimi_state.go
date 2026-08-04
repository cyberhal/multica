package execenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

const (
	kimiCodeStateEnv         = "KIMI_CODE_HOME"
	kimiCodeSupportedVersion = "0.29.2"
)

// KimiTaskState is the daemon-owned state projection for the supported Kimi
// Code generation. Home is issue-persistent when TaskPaths provides an issue
// root and task-local otherwise.
type KimiTaskState struct {
	Home string
	Env  map[string]string
}

// KimiTaskStateInput is the complete input to Kimi state preparation.
// SharedHome is read-only source state; all copied files are published beneath
// the canonical state root selected from Paths.
type KimiTaskStateInput struct {
	Paths      sandbox.TaskPaths
	SharedHome string
	CLIVersion string
}

// PrepareKimiTaskState prepares the Kimi Code 0.29.2 state contract. The
// supported generation stores configuration, credentials, sessions and logs
// beneath KIMI_CODE_HOME, so one exact root owns both fresh and resumed runs.
func PrepareKimiTaskState(input KimiTaskStateInput) (KimiTaskState, error) {
	if err := validateKimiCodeStateVersion(input.CLIVersion); err != nil {
		return KimiTaskState{}, err
	}

	home := input.Paths.TaskStateDir()
	if issueHome, ok := input.Paths.IssueStateDir(); ok {
		home = issueHome
	}
	if strings.TrimSpace(home) == "" {
		return KimiTaskState{}, fmt.Errorf("prepare Kimi task state: state root is empty")
	}

	// Kimi Code 0.29 reads provider/model configuration from config.toml and
	// OAuth material from credentials/. Session, log and cache outputs start
	// empty under the selected root and must not be copied from shared state.
	manifest := stateSeedManifest{entries: []stateSeedEntry{
		{
			sourceRelative:      "config.toml",
			destinationRelative: "config.toml",
			kind:                stateSeedFile,
			behavior:            stateSeedWritableIfMissing,
			optional:            true,
		},
		{
			sourceRelative:      "credentials",
			destinationRelative: "credentials",
			kind:                stateSeedDirectory,
			behavior:            stateSeedWritableIfMissing,
			optional:            true,
		},
	}}
	if err := seedKimiRuntimeStateIfPresent(input.SharedHome, home, manifest); err != nil {
		return KimiTaskState{}, fmt.Errorf("prepare Kimi Code 0.29.2 state: %w", err)
	}

	return KimiTaskState{
		Home: home,
		Env:  map[string]string{kimiCodeStateEnv: home},
	}, nil
}

func validateKimiCodeStateVersion(raw string) error {
	if raw != kimiCodeSupportedVersion {
		return fmt.Errorf("Kimi Code SRT requires exact version %s, got %q", kimiCodeSupportedVersion, raw)
	}
	return nil
}

// seedKimiRuntimeStateIfPresent permits a clean first run when the daemon's
// shared Kimi home has never been created. Any configured source that does
// exist still goes through the common fail-closed ownership, symlink, type and
// bounded-copy validation.
func seedKimiRuntimeStateIfPresent(sharedHome, destinationHome string, manifest stateSeedManifest) error {
	if strings.TrimSpace(sharedHome) == "" {
		return nil
	}
	if !filepath.IsAbs(sharedHome) {
		return fmt.Errorf("Kimi Code shared home must be absolute when configured")
	}
	info, err := os.Lstat(filepath.Clean(sharedHome))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect Kimi Code shared home: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Kimi Code shared home must not be a symlink")
	}
	if !info.IsDir() {
		return fmt.Errorf("Kimi Code shared home is not a directory")
	}
	return seedRuntimeState(sharedHome, destinationHome, manifest)
}
