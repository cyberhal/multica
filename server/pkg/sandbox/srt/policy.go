package srt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/pkg/agent"
	tasksandbox "github.com/multica-ai/multica/server/pkg/sandbox"
)

var mandatoryDenyWrite = []string{"/tmp/claude", "/private/tmp/claude"}

// Policy is the immutable compiled SRT policy for one validated task path set.
type Policy struct {
	paths  tasksandbox.TaskPaths
	config json.RawMessage
}

type runtimePolicyConfig struct {
	Network    runtimeNetworkPolicy    `json:"network"`
	Filesystem runtimeFilesystemPolicy `json:"filesystem"`
}

type runtimeNetworkPolicy struct {
	AllowedDomains    []string `json:"allowedDomains"`
	DeniedDomains     []string `json:"deniedDomains"`
	StrictAllowlist   bool     `json:"strictAllowlist"`
	AllowLocalBinding bool     `json:"allowLocalBinding"`
}

type runtimeFilesystemPolicy struct {
	DenyRead       []string `json:"denyRead"`
	AllowRead      []string `json:"allowRead"`
	AllowWrite     []string `json:"allowWrite"`
	DenyWrite      []string `json:"denyWrite"`
	AllowGitConfig bool     `json:"allowGitConfig"`
}

// NewPolicy compiles the only supported SRT filesystem/network boundary.
func NewPolicy(paths tasksandbox.TaskPaths) (Policy, error) {
	if paths.WorkDir() == "" || paths.TaskHome() == "" || paths.TaskTemp() == "" ||
		paths.ControlDir() == "" || paths.TaskStateDir() == "" {
		return Policy{}, errors.New("anthropic-srt policy requires validated task paths")
	}
	config, err := json.Marshal(runtimePolicyConfig{
		Network: runtimeNetworkPolicy{
			AllowedDomains:    []string{},
			DeniedDomains:     []string{},
			StrictAllowlist:   false,
			AllowLocalBinding: true,
		},
		Filesystem: runtimeFilesystemPolicy{
			DenyRead:       []string{},
			AllowRead:      []string{},
			AllowWrite:     paths.WritableRoots(),
			DenyWrite:      policyDenyWrite(paths),
			AllowGitConfig: false,
		},
	})
	if err != nil {
		return Policy{}, fmt.Errorf("compile anthropic-srt policy: %w", err)
	}
	return Policy{paths: paths, config: config}, nil
}

func policyDenyWrite(paths tasksandbox.TaskPaths) []string {
	denied := append([]string(nil), mandatoryDenyWrite...)
	return append(denied, filepath.Join(paths.WorkDir(), ".git"))
}

// NewLauncher binds a verified SRT installation to one compiled task policy.
func NewLauncher(installation Installation, policy Policy) (agent.RuntimeProcessLauncher, error) {
	if len(policy.config) == 0 || policy.paths.ControlDir() == "" {
		return nil, errors.New("anthropic-srt launcher requires a compiled policy")
	}
	if err := installation.Revalidate(); err != nil {
		return nil, err
	}
	if err := validateInstallationIsolation(installation, policy.paths); err != nil {
		return nil, err
	}
	if err := validateBoundaryCapability(installation); err != nil {
		return nil, err
	}
	wrapperEnvironment := policyEnvironment(policy.paths)
	bridge, err := newBridgeLauncherConfiguredWithEnvironment(
		installation,
		policy.paths.ControlDir(),
		policy.config,
		true,
		cleanupMarkedProcesses,
		wrapperEnvironment,
	)
	if err != nil {
		return nil, err
	}
	return &policyLauncher{bridge: bridge, paths: policy.paths}, nil
}

func validateInstallationIsolation(installation Installation, paths tasksandbox.TaskPaths) error {
	protectedPaths := filepath.SplitList(installation.DaemonPath)
	protectedPaths = append(protectedPaths,
		installation.NodePath,
		installation.SRTBinPath,
		installation.PackageRoot,
	)
	for _, dependency := range installation.Dependencies {
		protectedPaths = append(protectedPaths, dependency.Path)
	}
	for _, dependencyRoot := range protectedPaths {
		if dependencyRoot == "" {
			continue
		}
		for _, writableRoot := range paths.WritableRoots() {
			overlap, err := filesystemPathsOverlap(dependencyRoot, writableRoot)
			if err != nil {
				return fmt.Errorf("compare trusted SRT dependency path %q with writable task root %q: %w", dependencyRoot, writableRoot, err)
			}
			if overlap {
				return fmt.Errorf("anthropic-srt trusted dependency path %q overlaps writable task root %q", dependencyRoot, writableRoot)
			}
		}
	}
	return nil
}

func filesystemPathsOverlap(left, right string) (bool, error) {
	leftContains, err := filesystemPathContains(left, right)
	if err != nil || leftContains {
		return leftContains, err
	}
	return filesystemPathContains(right, left)
}

func filesystemPathContains(root, candidate string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	for current := candidate; ; current = filepath.Dir(current) {
		currentInfo, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(rootInfo, currentInfo) {
			return true, nil
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}

type policyLauncher struct {
	bridge agent.RuntimeProcessLauncher
	paths  tasksandbox.TaskPaths
}

// IsExternalSandboxRuntimeProcessLauncher marks the compiled SRT policy as the
// outer OS sandbox owner for security-sensitive provider adapters.
func (*policyLauncher) IsExternalSandboxRuntimeProcessLauncher() bool { return true }

// EnforcesRuntimeExecutableIdentity reports that bridge.mjs verifies the
// target digest inside the final wrapper immediately before target spawn.
func (*policyLauncher) EnforcesRuntimeExecutableIdentity() bool { return true }

// ExternalSandboxRuntimeBinding exposes only the task path identity needed to
// bind daemon provider state to this compiled policy.
func (l *policyLauncher) ExternalSandboxRuntimeBinding() agent.ExternalSandboxRuntimeBinding {
	return agent.ExternalSandboxRuntimeBinding{
		WorkDir:    l.paths.WorkDir(),
		ControlDir: l.paths.ControlDir(),
	}
}

func (l *policyLauncher) Prepare(ctx context.Context, spec agent.RuntimeProcessSpec) (agent.RuntimeProcess, error) {
	dir, err := filepath.EvalSymlinks(spec.Dir)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic-srt runtime cwd: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic-srt runtime cwd: %w", err)
	}
	if filepath.Clean(dir) != l.paths.WorkDir() {
		return nil, fmt.Errorf("anthropic-srt runtime cwd %q is not policy WorkDir %q", dir, l.paths.WorkDir())
	}
	if spec.ExecutableIdentity == nil {
		executable, err := canonicalFile(spec.Executable)
		if err != nil {
			return nil, fmt.Errorf("resolve anthropic-srt target executable identity: %w", err)
		}
		digest, err := hashFile(executable)
		if err != nil {
			return nil, fmt.Errorf("hash anthropic-srt target executable identity: %w", err)
		}
		spec.Executable = executable
		spec.ExecutableIdentity = &agent.RuntimeExecutableIdentity{
			CanonicalPath: executable,
			SHA256:        digest,
		}
	}
	spec.Dir = l.paths.WorkDir()
	spec.Env = replacePolicyEnvironment(spec.Env, policyEnvironment(l.paths), "CLAUDE_TMPDIR")
	return l.bridge.Prepare(ctx, spec)
}

func policyEnvironment(paths tasksandbox.TaskPaths) map[string]string {
	return map[string]string{
		"HOME":               paths.TaskHome(),
		"TMPDIR":             paths.TaskTemp(),
		"CLAUDE_CODE_TMPDIR": paths.TaskTemp(),
	}
}

func replacePolicyEnvironment(base []string, overrides map[string]string, remove ...string) []string {
	removed := make(map[string]struct{}, len(remove))
	for _, name := range remove {
		removed[name] = struct{}{}
	}
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, replaced := overrides[name]; replaced {
			continue
		}
		if _, drop := removed[name]; drop {
			continue
		}
		result = append(result, entry)
	}
	for name, value := range overrides {
		result = append(result, name+"="+value)
	}
	return result
}
