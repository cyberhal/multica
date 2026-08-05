//go:build agentintegration

package agent

import (
	"os"
	"testing"
)

func TestKimiSRTRealNativeAndNPMIdentitySmoke(t *testing.T) {
	switch kimiSRTRealIdentitySmokeGate(os.Getenv) {
	case "canonical":
		t.Skip("set canonical MULTICA_RUN_REAL_AGENT_SMOKE=1 before enabling a real Kimi identity probe")
	case "kimi_specific":
		t.Skip("set MULTICA_RUN_REAL_KIMI_SRT_SMOKE=1 and both executable paths after the canonical real-agent gate")
	case "paths":
		t.Fatal("both explicit Kimi native and npm executable paths are required")
	}
	tests := []struct {
		name         string
		environment  string
		distribution kimiSRTDistribution
	}{
		{name: "native", environment: "MULTICA_KIMI_SRT_NATIVE_EXECUTABLE", distribution: kimiSRTDistributionNative},
		{name: "npm", environment: "MULTICA_KIMI_SRT_NPM_EXECUTABLE", distribution: kimiSRTDistributionNPM},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			executable := os.Getenv(test.environment)
			if executable == "" {
				t.Fatalf("%s must name an exact local artifact", test.environment)
			}
			capability, err := ProbeKimiSRTCapability(executable)
			if err != nil {
				t.Fatal(err)
			}
			if capability.distribution != test.distribution || capability.Version() != kimiSRTSupportedVersion || capability.runtimeExecutableIdentity() == nil {
				t.Fatalf("unexpected %s capability", test.name)
			}
		})
	}
}

func TestKimiSRTRealIdentitySmokeRequiresCanonicalGate(t *testing.T) {
	values := map[string]string{
		"MULTICA_RUN_REAL_KIMI_SRT_SMOKE":    "1",
		"MULTICA_KIMI_SRT_NATIVE_EXECUTABLE": "/canary/native",
		"MULTICA_KIMI_SRT_NPM_EXECUTABLE":    "/canary/npm",
	}
	getenv := func(name string) string { return values[name] }
	if kimiSRTRealIdentitySmokeGate(getenv) != "canonical" {
		t.Fatal("Kimi-specific opt-in bypassed the canonical real-agent smoke gate")
	}
	values["MULTICA_RUN_REAL_AGENT_SMOKE"] = "1"
	if kimiSRTRealIdentitySmokeGate(getenv) != "ready" {
		t.Fatal("canonical and Kimi-specific gates did not enable the explicit-path identity probe")
	}
}

func kimiSRTRealIdentitySmokeGate(getenv func(string) string) string {
	if getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		return "canonical"
	}
	if getenv("MULTICA_RUN_REAL_KIMI_SRT_SMOKE") != "1" {
		return "kimi_specific"
	}
	if getenv("MULTICA_KIMI_SRT_NATIVE_EXECUTABLE") == "" || getenv("MULTICA_KIMI_SRT_NPM_EXECUTABLE") == "" {
		return "paths"
	}
	return "ready"
}
