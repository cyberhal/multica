package daemon

import (
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestSubscriptionUsageReportForRuntimeOnlyReturnsBuiltinCodexUsage(t *testing.T) {
	t.Parallel()

	d := &Daemon{
		runtimeIndex: map[string]Runtime{
			"codex-runtime":  {ID: "codex-runtime", Provider: "codex"},
			"claude-runtime": {ID: "claude-runtime", Provider: "claude"},
			"custom-codex":   {ID: "custom-codex", Provider: "codex", ProfileID: "profile-1"},
		},
	}
	fiveHourPercent := 23
	weeklyPercent := 61
	d.subscriptionUsage.Store(&protocol.RuntimeSubscriptionUsageReport{
		Supported:       true,
		FiveHourPercent: &fiveHourPercent,
		WeeklyPercent:   &weeklyPercent,
	})

	if got := d.subscriptionUsageReportForRuntime("codex-runtime"); got == nil {
		t.Fatal("builtin codex report = nil, want usage")
	}
	if got := d.subscriptionUsageReportForRuntime("claude-runtime"); got != nil {
		t.Fatalf("claude report = %#v, want nil", got)
	}
	if got := d.subscriptionUsageReportForRuntime("custom-codex"); got != nil {
		t.Fatalf("custom codex report = %#v, want nil", got)
	}
}
