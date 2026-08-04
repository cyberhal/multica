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
	kimiCodeDefaultHomeDir   = ".kimi-code"
	kimiCodeSupportedVersion = "0.29.2"
)

// KimiTaskState is the daemon-owned state projection for the supported Kimi
// Code generation. Home is issue-persistent when TaskPaths provides an issue
// root and task-local otherwise.
type KimiTaskState struct {
	Home string
	Env  map[string]string
}

// KimiSharedHome is the daemon-resolved, read-only source for Kimi state.
// Its opaque shape prevents an agent custom_env map from becoming a source
// path owner.
type KimiSharedHome struct {
	path  string
	valid bool
}

// Path returns the clean absolute source path. The path may not exist yet for
// a first-time Kimi user.
func (h KimiSharedHome) Path() string { return h.path }

// ResolveKimiSharedHome follows the pinned 0.29.2 provider contract using
// only the daemon process environment: non-empty KIMI_CODE_HOME wins,
// otherwise the default is <real user home>/.kimi-code. Agent custom_env is
// deliberately not an input.
func ResolveKimiSharedHome() (KimiSharedHome, error) {
	return resolveKimiSharedHome(os.LookupEnv, os.UserHomeDir)
}

func resolveKimiSharedHome(lookupEnv func(string) (string, bool), userHome func() (string, error)) (KimiSharedHome, error) {
	if override, present := lookupEnv(kimiCodeStateEnv); present && override != "" {
		return newKimiSharedHome(override, kimiCodeStateEnv)
	}
	home, err := userHome()
	if err != nil {
		return KimiSharedHome{}, fmt.Errorf("resolve Kimi Code user home: %w", err)
	}
	return newKimiSharedHome(filepath.Join(home, kimiCodeDefaultHomeDir), "Kimi Code default home")
}

func newKimiSharedHome(path, label string) (KimiSharedHome, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return KimiSharedHome{}, fmt.Errorf("%s must be an absolute path", label)
	}
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return KimiSharedHome{}, fmt.Errorf("%s must not be a filesystem root", label)
	}
	return KimiSharedHome{path: clean, valid: true}, nil
}

// KimiTaskStateInput is the complete input to Kimi state preparation.
// SharedHome is read-only source state; all copied files are published beneath
// the canonical state root selected from Paths.
type KimiTaskStateInput struct {
	Paths      sandbox.TaskPaths
	SharedHome KimiSharedHome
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
	if !input.SharedHome.valid {
		return KimiTaskState{}, fmt.Errorf("prepare Kimi task state: shared home was not constructed by ResolveKimiSharedHome")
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
	if err := seedKimiRuntimeStateIfPresent(input.SharedHome, home, input.Paths.WritableRoots(), manifest); err != nil {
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
func seedKimiRuntimeStateIfPresent(sharedHome KimiSharedHome, destinationHome string, writableRoots []string, manifest stateSeedManifest) error {
	if !sharedHome.valid {
		return fmt.Errorf("Kimi Code shared home was not constructed by ResolveKimiSharedHome")
	}
	info, err := os.Lstat(sharedHome.path)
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
	canonical, err := canonicalOwnedDirectory("shared Kimi Code home", sharedHome.path)
	if err != nil {
		return err
	}
	for _, writable := range writableRoots {
		overlap, err := existingDirectoriesOverlap(canonical, writable)
		if err != nil {
			return fmt.Errorf("compare shared Kimi Code home to SRT writable root: %w", err)
		}
		if overlap {
			return fmt.Errorf("shared Kimi Code home must be outside every SRT writable root")
		}
	}
	return seedRuntimeState(canonical, destinationHome, manifest)
}
