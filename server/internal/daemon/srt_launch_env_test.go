package daemon

import "testing"

func TestLayerExactManagedEnvironmentReplacesCaseAliases(t *testing.T) {
	env := map[string]string{
		"kimi_code_home": "/custom/lower",
		"KIMI_CODE_HOME": "/custom/upper",
		"UNRELATED":      "kept",
	}
	layerExactManagedEnvironment(env, map[string]string{"KIMI_CODE_HOME": "/task/kimi"})
	if got := env["KIMI_CODE_HOME"]; got != "/task/kimi" {
		t.Fatalf("KIMI_CODE_HOME = %q, want managed value", got)
	}
	if _, ok := env["kimi_code_home"]; ok {
		t.Fatal("case-variant custom KIMI_CODE_HOME survived managed layer")
	}
	if env["UNRELATED"] != "kept" {
		t.Fatal("unrelated environment value changed")
	}
}

func TestConfigureAnthropicSRTDaemonEnvironmentOwnsLoopbackRoutes(t *testing.T) {
	env := map[string]string{
		"multica_server_url": "http://attacker.invalid",
		"MULTICA_DAEMON_URL": "http://attacker.invalid",
		"NO_PROXY":           "localhost,::1",
	}
	if err := configureAnthropicSRTDaemonEnvironment(env, "http://localhost:8080/api?token=secret", 19514); err != nil {
		t.Fatal(err)
	}
	if got := env["MULTICA_SERVER_URL"]; got != "http://127.1:8080/api?token=secret" {
		t.Fatalf("MULTICA_SERVER_URL = %q", got)
	}
	if got := env["MULTICA_DAEMON_URL"]; got != "http://127.1:19514" {
		t.Fatalf("MULTICA_DAEMON_URL = %q", got)
	}
	if _, ok := env["multica_server_url"]; ok {
		t.Fatal("case-variant custom server URL survived managed layer")
	}
	if env["NO_PROXY"] != "localhost,::1" {
		t.Fatal("daemon environment helper widened NO_PROXY")
	}
}

func TestKimiManagedStateLayerPreservesCheckoutCapabilityAndLoopbackRoute(t *testing.T) {
	environment := map[string]string{
		repoCheckoutTokenEnv: "checkout-capability-canary",
		"MULTICA_DAEMON_URL": "http://attacker.invalid",
	}
	layerExactManagedEnvironment(environment, map[string]string{"KIMI_CODE_HOME": "/task/kimi"})
	if err := configureAnthropicSRTDaemonEnvironment(environment, "http://localhost:8080", 19514); err != nil {
		t.Fatal(err)
	}
	if environment[repoCheckoutTokenEnv] != "checkout-capability-canary" {
		t.Fatal("Kimi state layering removed the task checkout capability")
	}
	if environment["MULTICA_DAEMON_URL"] != "http://127.1:19514" {
		t.Fatalf("Kimi daemon route = %q, want proxy loopback", environment["MULTICA_DAEMON_URL"])
	}
	if environment["KIMI_CODE_HOME"] != "/task/kimi" {
		t.Fatal("Kimi managed state was not applied")
	}
}

func TestConfigureAnthropicSRTDaemonEnvironmentRejectsHTTPSLoopback(t *testing.T) {
	if err := configureAnthropicSRTDaemonEnvironment(map[string]string{}, "https://localhost:8443", 19514); err == nil {
		t.Fatal("expected HTTPS loopback rewrite to fail closed")
	}
}
