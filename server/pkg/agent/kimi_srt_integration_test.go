//go:build agentintegration

package agent

import (
	"os"
	"testing"
)

func TestKimiSRTRealPackageIdentitySmoke(t *testing.T) {
	if os.Getenv("MULTICA_RUN_REAL_KIMI_SRT_SMOKE") != "1" {
		t.Skip("set MULTICA_RUN_REAL_KIMI_SRT_SMOKE=1 to probe the installed official Kimi Code package")
	}
	capability, err := ProbeKimiSRTCapability("kimi")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("verified %s@%s executable %s", kimiSRTPackageName, capability.Version(), capability.ExecutablePath())
}
