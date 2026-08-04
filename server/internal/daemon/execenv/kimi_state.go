package execenv

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/multica-ai/multica/server/pkg/sandbox"
)

const (
	kimiCodeStateEnv       = "KIMI_CODE_HOME"
	kimiCodeSupportedMajor = 0
	kimiCodeSupportedMinor = 29
	kimiCodeSupportedPatch = 2
)

var kimiCodeVersionPattern = regexp.MustCompile(`v?(\d+)\.(\d+)\.(\d+)`)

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
	if err := seedRuntimeState(input.SharedHome, home, manifest); err != nil {
		return KimiTaskState{}, fmt.Errorf("prepare Kimi Code 0.29.2 state: %w", err)
	}

	return KimiTaskState{
		Home: home,
		Env:  map[string]string{kimiCodeStateEnv: home},
	}, nil
}

func validateKimiCodeStateVersion(raw string) error {
	match := kimiCodeVersionPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return fmt.Errorf("Kimi Code SRT requires version 0.29.2, got %q", raw)
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	patch, _ := strconv.Atoi(match[3])
	if major != kimiCodeSupportedMajor || minor != kimiCodeSupportedMinor || patch != kimiCodeSupportedPatch {
		return fmt.Errorf("Kimi Code SRT supports version 0.29.2, got %q", raw)
	}
	return nil
}
