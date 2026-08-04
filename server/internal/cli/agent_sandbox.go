package cli

import (
	"encoding/json"
	"fmt"
)

// SandboxPolicy is a serialized daemon-local agent sandbox selection. The
// daemon owns provider and platform resolution; this type keeps config parsing
// strict before a malformed value can reach that resolver.
type SandboxPolicy string

const (
	SandboxLegacy                 SandboxPolicy = "legacy"
	SandboxAnthropicSRT           SandboxPolicy = "anthropic-srt"
	SandboxCodexPermissionProfile SandboxPolicy = "codex-permission-profile"
)

// AgentSandboxConfig is the local, per-daemon sandbox selection persisted in
// config.json. An empty Default and a missing provider override both mean that
// resolution falls through to legacy behavior.
type AgentSandboxConfig struct {
	Default   SandboxPolicy            `json:"default,omitempty"`
	Providers map[string]SandboxPolicy `json:"providers,omitempty"`
}

// ParseSandboxPolicy validates a serialized policy name. The empty value is
// reserved for an absent setting and is accepted here so optional JSON fields
// retain their zero-value behavior.
func ParseSandboxPolicy(value string) (SandboxPolicy, error) {
	policy := SandboxPolicy(value)
	switch policy {
	case "", SandboxLegacy, SandboxAnthropicSRT, SandboxCodexPermissionProfile:
		return policy, nil
	default:
		return "", fmt.Errorf("invalid agent sandbox policy %q (allowed: legacy, anthropic-srt, codex-permission-profile)", value)
	}
}

// UnmarshalJSON makes enum errors fail config loading instead of surviving
// until an unrelated task happens to select the invalid value.
func (p *SandboxPolicy) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("agent sandbox policy must be a string: %w", err)
	}
	parsed, err := ParseSandboxPolicy(value)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}
