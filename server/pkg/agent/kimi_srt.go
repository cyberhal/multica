package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	kimiSRTSupportedMajor = 0
	kimiSRTSupportedMinor = 29
	kimiSRTSupportedPatch = 2
	kimiSRTAgentName      = "Kimi Code CLI"
	kimiSRTStateEnv       = "KIMI_CODE_HOME"
)

// KimiSRTRuntimePolicy is an immutable capability snapshot for the pinned
// Kimi Code generation. Construction binds the observed CLI version to the
// exact daemon-prepared state root; the backend re-verifies both before it can
// submit model input.
type KimiSRTRuntimePolicy struct {
	version   semver
	stateHome string
}

// NewKimiSRTRuntimePolicy constructs the Kimi Code 0.29.2 external-sandbox
// policy. Other generations fail closed until their state and ACP contracts
// are independently pinned.
func NewKimiSRTRuntimePolicy(detectedVersion, stateHome string) (*KimiSRTRuntimePolicy, error) {
	version, err := parseSemver(detectedVersion)
	if err != nil {
		return nil, fmt.Errorf("Kimi Code SRT capability version: %w", err)
	}
	if version.Major != kimiSRTSupportedMajor || version.Minor != kimiSRTSupportedMinor || version.Patch != kimiSRTSupportedPatch {
		return nil, fmt.Errorf("Kimi Code SRT supports version 0.29.2, got %q", detectedVersion)
	}
	home, err := canonicalKimiSRTStateHome(stateHome)
	if err != nil {
		return nil, err
	}
	return &KimiSRTRuntimePolicy{version: version, stateHome: home}, nil
}

func canonicalKimiSRTStateHome(path string) (string, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("Kimi Code SRT state home must be an absolute existing directory")
	}
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return "", fmt.Errorf("Kimi Code SRT state home must not be a filesystem root")
	}
	leaf, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("inspect Kimi Code SRT state home: %w", err)
	}
	if leaf.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("Kimi Code SRT state home must not be a symlink")
	}
	canonical, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve Kimi Code SRT state home: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("canonicalize Kimi Code SRT state home: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat Kimi Code SRT state home: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Kimi Code SRT state home is not a directory")
	}
	if canonical != clean {
		return "", fmt.Errorf("Kimi Code SRT state home must already be canonical")
	}
	return canonical, nil
}

func validateKimiSRTConfig(cfg Config) error {
	policy := cfg.KimiSRTRuntimePolicy
	if policy == nil {
		return nil
	}
	if policy.version == (semver{}) || strings.TrimSpace(policy.stateHome) == "" {
		return fmt.Errorf("Kimi Code SRT runtime policy was not constructed by NewKimiSRTRuntimePolicy")
	}
	detected, err := parseSemver(cfg.CLIVersion)
	if err != nil {
		return fmt.Errorf("Kimi Code SRT detected version: %w", err)
	}
	if detected != policy.version {
		return fmt.Errorf("Kimi Code SRT capability version changed from %d.%d.%d to %q",
			policy.version.Major, policy.version.Minor, policy.version.Patch, cfg.CLIVersion)
	}
	if !cfg.RuntimeProcessLauncher.selected || cfg.RuntimeProcessLauncher.launcher == nil {
		return fmt.Errorf("Kimi Code SRT requires an explicitly selected runtime process launcher")
	}
	if _, direct := cfg.RuntimeProcessLauncher.launcher.(directRuntimeProcessLauncher); direct {
		return fmt.Errorf("Kimi Code SRT cannot use the direct runtime process launcher")
	}

	stateHome := ""
	stateOwners := 0
	for key, value := range cfg.Env {
		if strings.EqualFold(strings.TrimSpace(key), kimiSRTStateEnv) {
			stateOwners++
			stateHome = value
		}
	}
	if stateOwners != 1 || stateHome != policy.stateHome {
		return fmt.Errorf("Kimi Code SRT requires exactly one daemon-owned KIMI_CODE_HOME")
	}
	return nil
}

func (p *KimiSRTRuntimePolicy) verifyInitialize(result json.RawMessage) error {
	if p == nil {
		return nil
	}
	var response struct {
		ProtocolVersion   int             `json:"protocolVersion"`
		AgentCapabilities json.RawMessage `json:"agentCapabilities"`
		AgentInfo         struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return fmt.Errorf("decode Kimi Code SRT initialize capability: %w", err)
	}
	if response.ProtocolVersion != 1 {
		return fmt.Errorf("Kimi Code SRT initialize protocolVersion = %d, want 1", response.ProtocolVersion)
	}
	if response.AgentInfo.Name != kimiSRTAgentName {
		return fmt.Errorf("Kimi Code SRT initialize agentInfo.name = %q, want %q", response.AgentInfo.Name, kimiSRTAgentName)
	}
	version, err := parseSemver(response.AgentInfo.Version)
	if err != nil {
		return fmt.Errorf("Kimi Code SRT initialize agentInfo.version: %w", err)
	}
	if version != p.version {
		return fmt.Errorf("Kimi Code SRT initialize version changed from %d.%d.%d to %q",
			p.version.Major, p.version.Minor, p.version.Patch, response.AgentInfo.Version)
	}
	if len(response.AgentCapabilities) == 0 || string(response.AgentCapabilities) == "null" {
		return fmt.Errorf("Kimi Code SRT initialize omitted agentCapabilities")
	}
	return nil
}

// selectKimi029PermissionOption accepts only the exact canonical option set
// emitted by @moonshot-ai/kimi-code 0.29. A recognized single-action reject is
// still selected for an unexpected request shape so the agent can end the
// action cleanly; otherwise the caller returns a JSON-RPC error.
func selectKimi029PermissionOption(params json.RawMessage) (optionID string, grant bool, ok bool) {
	var request struct {
		Options []acpPermissionOption `json:"options"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return "", false, false
	}
	want := map[string]string{
		"approve_once":   acpKindAllowOnce,
		"approve_always": acpKindAllowAlways,
		"reject":         acpKindRejectOnce,
	}
	seen := make(map[string]struct{}, len(request.Options))
	exactCanonicalSet := len(request.Options) == len(want)
	for _, option := range request.Options {
		kind, recognized := want[option.OptionID]
		if !recognized || option.Kind != kind {
			exactCanonicalSet = false
			continue
		}
		if _, duplicate := seen[option.OptionID]; duplicate {
			exactCanonicalSet = false
			continue
		}
		seen[option.OptionID] = struct{}{}
	}
	if exactCanonicalSet && len(seen) == len(want) {
		return "approve_once", true, true
	}
	for _, option := range request.Options {
		if option.OptionID == "reject" && option.Kind == acpKindRejectOnce {
			return option.OptionID, false, true
		}
	}
	return "", false, false
}
