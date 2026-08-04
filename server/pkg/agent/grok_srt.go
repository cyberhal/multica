package agent

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const supportedGrokSRTVersion = "0.2.118"

type grokRuntimePolicyMode uint8

const (
	grokRuntimeLegacy grokRuntimePolicyMode = iota
	grokRuntimeExternalSRT
)

// GrokRuntimePolicy is an immutable, closed policy snapshot. Its zero value is
// the legacy launch; the external-SRT value can only be constructed for the
// generation whose inner sandbox and leader controls were verified.
type GrokRuntimePolicy struct {
	mode grokRuntimePolicyMode
	home string
}

// NewGrokSRTRuntimePolicy constructs the Grok half of an external-SRT launch.
// The outer launcher is validated separately when the backend is constructed.
func NewGrokSRTRuntimePolicy(version, home string) (GrokRuntimePolicy, error) {
	detected, err := parseSemver(version)
	if err != nil {
		return GrokRuntimePolicy{}, fmt.Errorf("prove Grok SRT capability: %w", err)
	}
	supported, _ := parseSemver(supportedGrokSRTVersion)
	if detected != supported {
		return GrokRuntimePolicy{}, fmt.Errorf("Grok SRT requires verified Grok Build CLI %s; detected %q", supportedGrokSRTVersion, version)
	}
	home = filepath.Clean(strings.TrimSpace(home))
	if home == "." || !filepath.IsAbs(home) || filepath.Dir(home) == home {
		return GrokRuntimePolicy{}, errors.New("Grok SRT requires an exact absolute task-local GROK_HOME")
	}
	return GrokRuntimePolicy{mode: grokRuntimeExternalSRT, home: home}, nil
}

func (policy GrokRuntimePolicy) externalSRT() bool {
	return policy.mode == grokRuntimeExternalSRT
}

func (policy GrokRuntimePolicy) validate(launcher RuntimeProcessLauncherSelection) error {
	switch policy.mode {
	case grokRuntimeLegacy:
		return nil
	case grokRuntimeExternalSRT:
		if !launcher.isExternalSandbox() {
			return errors.New("Grok SRT requires an explicitly selected external-sandbox runtime process launcher")
		}
		return nil
	default:
		return errors.New("invalid Grok runtime policy")
	}
}

var grokSRTSecurityOwnerArgs = func() map[string]blockedArgMode {
	blocked := make(map[string]blockedArgMode, len(grokBlockedArgs)+12)
	for flag, mode := range grokBlockedArgs {
		blocked[flag] = mode
	}
	for flag, mode := range map[string]blockedArgMode{
		"--":                 blockedStandalone,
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
