package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const supportedGrokSRTVersion = "0.2.118"

const grokSRTCapabilityProbeTimeout = 5 * time.Second

const (
	// These stage names cross the package boundary into daemon launch setup.
	// Keep them daemon-owned and stable; provider output and filesystem paths
	// must never be interpolated into an external-SRT diagnostic.
	GrokExternalSRTStageCapabilityProbe  = "capability probe"
	GrokExternalSRTStagePolicyValidation = "runtime policy validation"
)

var exactGrokSRTVersion = regexp.MustCompile(`^(?:grok\s+)?0\.2\.118(?:\s+\([0-9A-Za-z._-]+\))?$`)

type grokRuntimePolicyMode uint8

const (
	grokRuntimeLegacy grokRuntimePolicyMode = iota
	grokRuntimeExternalSRT
)

// GrokRuntimePolicy is an immutable, closed policy snapshot. Its zero value is
// the legacy launch; the external-SRT value can only be constructed for the
// generation whose inner sandbox and leader controls were verified.
type GrokRuntimePolicy struct {
	mode           grokRuntimePolicyMode
	home           string
	executablePath string
	cliVersion     string
	executableHash [sha256.Size]byte
}

type grokExternalSRTBoundaryError struct {
	stage string
}

func (err *grokExternalSRTBoundaryError) Error() string {
	return grokExternalSRTFailureMessage(err.stage)
}

// SanitizeGrokExternalSRTError closes the final external-SRT error boundary.
// The raw cause remains available to the internal probe/policy owner, but is
// deliberately not retained or unwrapped by the returned error.
func SanitizeGrokExternalSRTError(stage string, cause error) error {
	if cause == nil {
		return nil
	}
	return &grokExternalSRTBoundaryError{stage: stage}
}

func grokExternalSRTFailureMessage(stage string) string {
	return fmt.Sprintf("grok external SRT %s failed; provider details suppressed", stage)
}

// ProbeGrokSRTCapability binds the exact task-local state root to the verified
// Grok executable generation and command surface used by external SRT.
func ProbeGrokSRTCapability(ctx context.Context, executablePath, version, home string) (GrokRuntimePolicy, error) {
	version = strings.TrimSpace(version)
	if !exactGrokSRTVersion.MatchString(version) {
		return GrokRuntimePolicy{}, fmt.Errorf("Grok SRT requires exact Grok Build CLI %s; detected %q", supportedGrokSRTVersion, version)
	}
	home = filepath.Clean(strings.TrimSpace(home))
	if home == "." || !filepath.IsAbs(home) || filepath.Dir(home) == home {
		return GrokRuntimePolicy{}, errors.New("Grok SRT requires an exact absolute task-local GROK_HOME")
	}

	resolved, err := exec.LookPath(executablePath)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("resolve Grok SRT executable %q: %w", executablePath, err)
	}
	resolved, err = filepath.EvalSymlinks(resolved)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("resolve Grok SRT executable symlinks: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("canonicalize Grok SRT executable: %w", err)
	}
	beforeHash, err := hashGrokSRTExecutable(resolved)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("hash Grok SRT executable: %w", err)
	}

	probeCtx, cancel := context.WithTimeout(ctx, grokSRTCapabilityProbeTimeout)
	defer cancel()
	versionOutput, err := runGrokSRTCapabilityCommand(probeCtx, resolved, "--version")
	if err != nil {
		return GrokRuntimePolicy{}, err
	}
	detectedVersion := strings.TrimSpace(string(versionOutput))
	if !exactGrokSRTVersion.MatchString(detectedVersion) {
		return GrokRuntimePolicy{}, fmt.Errorf("Grok SRT executable reported unsupported version %q", detectedVersion)
	}
	configuredVersion, _ := parseSemver(version)
	executableVersion, _ := parseSemver(detectedVersion)
	if configuredVersion != executableVersion {
		return GrokRuntimePolicy{}, fmt.Errorf("Grok SRT executable version %q does not match configured version %q", detectedVersion, version)
	}

	help, err := runGrokSRTCapabilityCommand(
		probeCtx,
		resolved,
		"--no-auto-update", "--sandbox", "off", "agent", "--always-approve", "--no-leader", "stdio", "--help",
	)
	if err != nil {
		return GrokRuntimePolicy{}, err
	}
	if !bytes.Contains(help, []byte("Usage: grok agent stdio")) {
		return GrokRuntimePolicy{}, errors.New("Grok SRT capability probe did not reach the ACP stdio command")
	}
	afterHash, err := hashGrokSRTExecutable(resolved)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("re-hash Grok SRT executable: %w", err)
	}
	if beforeHash != afterHash {
		return GrokRuntimePolicy{}, errors.New("Grok SRT executable changed during capability probe")
	}
	return GrokRuntimePolicy{
		mode: grokRuntimeExternalSRT, home: home, executablePath: filepath.Clean(resolved),
		cliVersion: version, executableHash: beforeHash,
	}, nil
}

func (policy GrokRuntimePolicy) externalSRT() bool {
	return policy.mode == grokRuntimeExternalSRT
}

func (policy GrokRuntimePolicy) runtimeExecutableIdentity() *RuntimeExecutableIdentity {
	if !policy.externalSRT() {
		return nil
	}
	return &RuntimeExecutableIdentity{
		CanonicalPath: policy.executablePath,
		SHA256:        hex.EncodeToString(policy.executableHash[:]),
	}
}

func (policy GrokRuntimePolicy) validate(cfg Config) error {
	switch policy.mode {
	case grokRuntimeLegacy:
		if cfg.RuntimeProcessLauncher.isExternalSandbox() {
			return errors.New("Grok legacy runtime policy cannot use an external sandbox launcher")
		}
		return nil
	case grokRuntimeExternalSRT:
		if policy.executablePath == "" || policy.cliVersion == "" || policy.home == "" {
			return errors.New("invalid Grok SRT runtime policy")
		}
		if !cfg.RuntimeProcessLauncher.isExternalSandbox() {
			return errors.New("Grok SRT requires an explicitly selected external-sandbox runtime process launcher")
		}
		if !cfg.RuntimeProcessLauncher.enforcesRuntimeExecutableIdentity() {
			return errors.New("Grok SRT requires final-spawn executable identity enforcement")
		}
		configured, err := exec.LookPath(cfg.ExecutablePath)
		if err != nil {
			return fmt.Errorf("resolve configured Grok SRT executable: %w", err)
		}
		configured, err = filepath.EvalSymlinks(configured)
		if err != nil {
			return fmt.Errorf("resolve configured Grok SRT executable symlinks: %w", err)
		}
		configured, err = filepath.Abs(configured)
		if err != nil {
			return fmt.Errorf("canonicalize configured Grok SRT executable: %w", err)
		}
		if filepath.Clean(configured) != policy.executablePath {
			return errors.New("configured Grok SRT executable does not match the capability probe")
		}
		if strings.TrimSpace(cfg.CLIVersion) != policy.cliVersion {
			return fmt.Errorf("Grok SRT capability version changed after probe: probed %q, configured %q", policy.cliVersion, cfg.CLIVersion)
		}
		currentHash, err := hashGrokSRTExecutable(policy.executablePath)
		if err != nil {
			return fmt.Errorf("revalidate Grok SRT executable: %w", err)
		}
		if currentHash != policy.executableHash {
			return errors.New("Grok SRT executable changed after capability probe")
		}
		return nil
	default:
		return errors.New("invalid Grok runtime policy")
	}
}

func (policy GrokRuntimePolicy) verifyInitialize(result []byte) error {
	if !policy.externalSRT() {
		return nil
	}
	var response struct {
		ProtocolVersion int `json:"protocolVersion"`
		Meta            struct {
			AgentVersion string `json:"agentVersion"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return fmt.Errorf("decode Grok SRT initialize capability: %w", err)
	}
	if response.ProtocolVersion != 1 {
		return fmt.Errorf("Grok SRT initialize protocolVersion = %d, want 1", response.ProtocolVersion)
	}
	if response.Meta.AgentVersion != supportedGrokSRTVersion {
		return fmt.Errorf("Grok SRT initialize agentVersion = %q, want %q", response.Meta.AgentVersion, supportedGrokSRTVersion)
	}
	return nil
}

func runGrokSRTCapabilityCommand(ctx context.Context, executable string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	hideAgentWindow(cmd)
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Grok SRT capability probe timed out: %w", ctx.Err())
		}
		return nil, fmt.Errorf("Grok SRT capability command failed: %w", err)
	}
	return output, nil
}

func hashGrokSRTExecutable(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return digest, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return digest, errors.New("executable is not a regular file")
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

var grokSRTSecurityOwnerArgs = func() map[string]blockedArgMode {
	blocked := make(map[string]blockedArgMode, len(grokBlockedArgs)+12)
	for flag, mode := range grokBlockedArgs {
		blocked[flag] = mode
	}
	for flag, mode := range map[string]blockedArgMode{
		"--":                 blockedStandalone,
		"-h":                 blockedStandalone,
		"--help":             blockedStandalone,
		"help":               blockedStandalone,
		"--sandbox":          blockedWithValue,
		"--leader":           blockedStandalone,
		"--no-leader":        blockedStandalone,
		"--leader-socket":    blockedWithValue,
		"--agent-profile":    blockedWithValue,
		"--plugin-dir":       blockedWithValue,
		"--allow":            blockedWithValue,
		"--deny":             blockedWithValue,
		"--tools":            blockedWithValue,
		"--disallowed-tools": blockedWithValue,
		"--debug-file":       blockedWithValue,
	} {
		blocked[flag] = mode
	}
	return blocked
}()

func validateGrokSRTArgs(extraArgs, customArgs []string) error {
	for _, sourceArgs := range []struct {
		source string
		args   []string
	}{
		{source: "runtime profile fixed args", args: extraArgs},
		{source: "agent custom args", args: customArgs},
	} {
		for index := 0; index < len(sourceArgs.args); index++ {
			arg := unshellQuoteArg(sourceArgs.args[index])
			flag := arg
			if equals := strings.IndexByte(arg, '='); equals > 0 {
				flag = arg[:equals]
			}
			if _, blocked := grokSRTSecurityOwnerArgs[flag]; blocked {
				return fmt.Errorf("%s cannot set Grok SRT security owner %q", sourceArgs.source, flag)
			}
		}
	}
	return nil
}

func layerGrokSRTEnv(env []string, policy GrokRuntimePolicy) []string {
	for _, managed := range []struct{ key, value string }{
		{key: "GROK_HOME", value: policy.home},
		{key: "GROK_SANDBOX", value: "off"},
	} {
		filtered := env[:0]
		for _, entry := range env {
			key, _, _ := strings.Cut(entry, "=")
			if strings.EqualFold(key, managed.key) {
				continue
			}
			filtered = append(filtered, entry)
		}
		env = append(filtered, managed.key+"="+managed.value)
	}
	return env
}
