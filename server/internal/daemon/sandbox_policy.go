package daemon

import (
	"fmt"
	"sort"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
)

// SandboxPolicy is the single OS policy owner selected for an agent task.
// The serialized values live with CLIConfig; daemon owns their resolution.
type SandboxPolicy = cli.SandboxPolicy

const (
	SandboxLegacy                 = cli.SandboxLegacy
	SandboxAnthropicSRT           = cli.SandboxAnthropicSRT
	SandboxCodexPermissionProfile = cli.SandboxCodexPermissionProfile
)

// SandboxPolicySet is an immutable snapshot of daemon-local sandbox config.
// Its private map is copied at construction so a task never observes config
// mutation part-way through selection.
type SandboxPolicySet struct {
	defaultPolicy SandboxPolicy
	providers     map[string]SandboxPolicy
}

// SandboxPolicySelection describes the normalized configured value and the
// precedence layer that supplied it. Platform/provider validation remains in
// Resolve so config inspection can still explain a default that only some
// tasks can use.
type SandboxPolicySelection struct {
	Policy SandboxPolicy
	Source string
}

// ConfigurableSandboxProviders returns the provider keys accepted by the
// daemon-local selector in stable display order.
func ConfigurableSandboxProviders() []string {
	return []string{"codex", "claude", "kimi", "grok"}
}

// NewSandboxPolicySet validates and snapshots daemon-local sandbox config.
func NewSandboxPolicySet(config cli.AgentSandboxConfig) (SandboxPolicySet, error) {
	defaultPolicy, err := cli.ParseSandboxPolicy(string(config.Default))
	if err != nil {
		return SandboxPolicySet{}, fmt.Errorf("agent_sandbox.default: %w", err)
	}

	providers := make(map[string]SandboxPolicy, len(config.Providers))
	providerNames := make([]string, 0, len(config.Providers))
	for provider := range config.Providers {
		providerNames = append(providerNames, provider)
	}
	sort.Strings(providerNames)
	for _, provider := range providerNames {
		policy, err := cli.ParseSandboxPolicy(string(config.Providers[provider]))
		if err != nil {
			return SandboxPolicySet{}, fmt.Errorf("agent_sandbox.providers.%s: %w", provider, err)
		}
		if !isConfigurableSandboxProvider(provider) {
			return SandboxPolicySet{}, fmt.Errorf("agent_sandbox provider override %q is unsupported (supported: %s)", provider, strings.Join(ConfigurableSandboxProviders(), ", "))
		}
		if policy == "" {
			continue
		}
		if err := validateSandboxProviderPolicy(provider, policy, "provider override"); err != nil {
			return SandboxPolicySet{}, err
		}
		providers[provider] = policy
	}

	return SandboxPolicySet{defaultPolicy: defaultPolicy, providers: providers}, nil
}

// Resolve returns the single policy selected for provider on goos.
func (s SandboxPolicySet) Resolve(provider, goos string) (SandboxPolicy, error) {
	selection, err := s.resolve(provider, goos)
	return selection.Policy, err
}

// ConfiguredSelection applies override/default/implicit precedence without
// provider or platform validation. Resolve applies those task-specific gates
// to this exact normalized value.
func (s SandboxPolicySet) ConfiguredSelection(provider string) SandboxPolicySelection {
	policy := s.defaultPolicy
	source := "default"
	if override, ok := s.providers[provider]; ok {
		policy = override
		source = "override"
	}
	if policy == "" {
		policy = SandboxLegacy
		source = "implicit"
	}
	return SandboxPolicySelection{Policy: policy, Source: source}
}

// usesAnthropicSRT reports whether any supported provider can resolve to SRT
// from this immutable config snapshot. It deliberately ignores which runtimes
// are currently installed; startup probing is advisory and task launch still
// performs the authoritative per-provider check.
func (s SandboxPolicySet) usesAnthropicSRT() bool {
	for _, provider := range ConfigurableSandboxProviders() {
		if s.ConfiguredSelection(provider).Policy == SandboxAnthropicSRT {
			return true
		}
	}
	return false
}

func (s SandboxPolicySet) resolve(provider, goos string) (SandboxPolicySelection, error) {
	selection := s.ConfiguredSelection(provider)
	policy := selection.Policy
	source := selection.Source
	if err := validateSandboxProviderPolicy(provider, policy, source); err != nil {
		return SandboxPolicySelection{}, err
	}

	switch policy {
	case SandboxAnthropicSRT:
		if goos != "darwin" && goos != "linux" {
			return SandboxPolicySelection{}, fmt.Errorf("agent sandbox policy %q from %s is unsupported for provider %q on %s (supported platforms: darwin, linux)", policy, source, provider, displayGOOS(goos))
		}
	case SandboxCodexPermissionProfile:
		if goos != "darwin" {
			return SandboxPolicySelection{}, fmt.Errorf("agent sandbox policy %q from %s is only supported for provider %q on darwin (host=%s)", policy, source, provider, displayGOOS(goos))
		}
	}
	return selection, nil
}

func validateSandboxProviderPolicy(provider string, policy SandboxPolicy, source string) error {
	switch policy {
	case SandboxLegacy:
		return nil
	case SandboxAnthropicSRT:
		if !isConfigurableSandboxProvider(provider) {
			return fmt.Errorf("agent sandbox policy %q from %s is unsupported for provider %q (supported providers: %s)", policy, source, provider, strings.Join(ConfigurableSandboxProviders(), ", "))
		}
		return nil
	case SandboxCodexPermissionProfile:
		if provider != "codex" {
			return fmt.Errorf("agent sandbox policy %q from %s is only valid for provider %q (got %q)", policy, source, "codex", provider)
		}
		return nil
	default:
		return fmt.Errorf("invalid agent sandbox policy %q from %s", policy, source)
	}
}

func isConfigurableSandboxProvider(provider string) bool {
	for _, supported := range ConfigurableSandboxProviders() {
		if provider == supported {
			return true
		}
	}
	return false
}

func displayGOOS(goos string) string {
	if strings.TrimSpace(goos) == "" {
		return "unknown"
	}
	return goos
}
