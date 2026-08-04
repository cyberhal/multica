package daemon

import (
	"fmt"
	"strings"
)

// layerExactManagedEnvironment gives one already-selected daemon policy final
// ownership of its provider-specific environment names. Unlike
// layerManagedTaskEnvironment, this helper is intentionally not a global
// allowlist: callers pass the closed keys produced by a typed launch snapshot.
func layerExactManagedEnvironment(agentEnv, managedEnv map[string]string) {
	managedNames := make(map[string]struct{}, len(managedEnv))
	for key := range managedEnv {
		if name := strings.ToUpper(strings.TrimSpace(key)); name != "" {
			managedNames[name] = struct{}{}
		}
	}
	for key := range agentEnv {
		if _, managed := managedNames[strings.ToUpper(strings.TrimSpace(key))]; managed {
			delete(agentEnv, key)
		}
	}
	for key, value := range managedEnv {
		if strings.TrimSpace(key) != "" {
			agentEnv[key] = value
		}
	}
}

func configureAnthropicSRTDaemonEnvironment(agentEnv map[string]string, serverURL string, healthPort int) error {
	proxyURL, err := proxyRoutableSRTURL(serverURL)
	if err != nil {
		return fmt.Errorf("configure anthropic SRT server URL: %w", err)
	}
	layerExactManagedEnvironment(agentEnv, map[string]string{
		"MULTICA_SERVER_URL": proxyURL,
		"MULTICA_DAEMON_URL": fmt.Sprintf("http://%s:%d", srtProxyLoopbackHost, healthPort),
	})
	return nil
}
