package agent

import (
	"errors"
	"fmt"
)

type codexRuntimePolicyKind uint8

const (
	codexRuntimePolicyLegacy codexRuntimePolicyKind = iota
	codexRuntimePolicyPermissionProfile
	codexRuntimePolicyExternalSRT
)

// CodexRuntimePolicy is the immutable, closed selection of the one component
// allowed to own Codex's runtime security posture. Its zero value is the
// legacy policy so callers with no daemon sandbox configuration retain the
// historical byte-for-byte launch path.
type CodexRuntimePolicy struct {
	kind             codexRuntimePolicyKind
	permissionPolicy *CodexPermissionPolicy
	externalLauncher RuntimeProcessLauncherSelection
	codexHome        string
}

// NewCodexLegacyRuntimePolicy selects Codex's historical native behavior.
func NewCodexLegacyRuntimePolicy() CodexRuntimePolicy {
	return CodexRuntimePolicy{kind: codexRuntimePolicyLegacy}
}

// NewCodexPermissionProfileRuntimePolicy selects the daemon-owned named
// permission profile. A nil or malformed profile cannot form a policy.
func NewCodexPermissionProfileRuntimePolicy(permissionPolicy *CodexPermissionPolicy) (CodexRuntimePolicy, error) {
	if permissionPolicy == nil {
		return CodexRuntimePolicy{}, errors.New("Codex permission-profile runtime policy requires a permission policy")
	}
	if _, err := permissionPolicy.snapshot(permissionPolicy.workspaceRoot); err != nil {
		return CodexRuntimePolicy{}, fmt.Errorf("construct Codex permission-profile runtime policy: %w", err)
	}
	return CodexRuntimePolicy{kind: codexRuntimePolicyPermissionProfile, permissionPolicy: permissionPolicy}, nil
}

// NewCodexExternalSRTRuntimePolicy selects Anthropic SRT as Codex's sole OS
// sandbox. The exact task/issue-local CODEX_HOME and external launcher are
// captured together so neither can drift after construction.
func NewCodexExternalSRTRuntimePolicy(launcher RuntimeProcessLauncher, codexHome string) (CodexRuntimePolicy, error) {
	externalLauncher, ok := launcher.(ExternalSandboxRuntimeProcessLauncher)
	if !ok || externalLauncher == nil || isNilRuntimeProcessLauncher(externalLauncher) || !externalLauncher.IsExternalSandboxRuntimeProcessLauncher() {
		return CodexRuntimePolicy{}, errors.New("Codex external-SRT runtime policy requires an external sandbox launcher")
	}
	home, err := canonicalCodexPolicyPath(codexHome)
	if err != nil {
		return CodexRuntimePolicy{}, fmt.Errorf("construct Codex external-SRT runtime policy CODEX_HOME: %w", err)
	}
	selection, err := SelectRuntimeProcessLauncher(externalLauncher)
	if err != nil {
		return CodexRuntimePolicy{}, fmt.Errorf("construct Codex external-SRT runtime policy launcher: %w", err)
	}
	return CodexRuntimePolicy{
		kind:             codexRuntimePolicyExternalSRT,
		externalLauncher: selection,
		codexHome:        home,
	}, nil
}

func (p CodexRuntimePolicy) snapshot(cwd, configuredCodexHome string, configuredLauncher RuntimeProcessLauncherSelection) (CodexRuntimePolicy, error) {
	switch p.kind {
	case codexRuntimePolicyLegacy:
		if p.permissionPolicy != nil || p.externalLauncher.selected || p.codexHome != "" {
			return CodexRuntimePolicy{}, errors.New("invalid Codex legacy runtime policy fields")
		}
		if configuredLauncher.isExternalSandbox() {
			return CodexRuntimePolicy{}, errors.New("Codex legacy runtime policy cannot use an external sandbox launcher")
		}
		return NewCodexLegacyRuntimePolicy(), nil
	case codexRuntimePolicyPermissionProfile:
		if p.permissionPolicy == nil || p.externalLauncher.selected || p.codexHome != "" {
			return CodexRuntimePolicy{}, errors.New("invalid Codex permission-profile runtime policy fields")
		}
		if configuredLauncher.isExternalSandbox() {
			return CodexRuntimePolicy{}, errors.New("Codex permission-profile runtime policy cannot be nested in an external sandbox")
		}
		permissionPolicy, err := p.permissionPolicy.snapshot(cwd)
		if err != nil {
			return CodexRuntimePolicy{}, fmt.Errorf("invalid Codex permission policy: %w", err)
		}
		return CodexRuntimePolicy{kind: codexRuntimePolicyPermissionProfile, permissionPolicy: permissionPolicy}, nil
	case codexRuntimePolicyExternalSRT:
		if p.permissionPolicy != nil || !p.externalLauncher.selected || !p.externalLauncher.isExternalSandbox() || p.codexHome == "" {
			return CodexRuntimePolicy{}, errors.New("invalid Codex external-SRT runtime policy fields")
		}
		home, err := canonicalCodexPolicyPath(configuredCodexHome)
		if err != nil {
			return CodexRuntimePolicy{}, fmt.Errorf("validate Codex external-SRT CODEX_HOME: %w", err)
		}
		if home != p.codexHome {
			return CodexRuntimePolicy{}, errors.New("Codex external-SRT CODEX_HOME does not match the immutable policy root")
		}
		return p, nil
	default:
		return CodexRuntimePolicy{}, errors.New("unknown Codex runtime policy")
	}
}

func (p CodexRuntimePolicy) isPermissionProfile() bool {
	return p.kind == codexRuntimePolicyPermissionProfile
}

func (p CodexRuntimePolicy) isExternalSRT() bool {
	return p.kind == codexRuntimePolicyExternalSRT
}

func (p CodexRuntimePolicy) isManaged() bool {
	return p.isPermissionProfile() || p.isExternalSRT()
}

func (p CodexRuntimePolicy) launcher(configured RuntimeProcessLauncherSelection) RuntimeProcessLauncherSelection {
	if p.isExternalSRT() {
		return p.externalLauncher
	}
	return configured
}
