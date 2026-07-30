package handler

import (
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestRuntimeSubscriptionUsageUpdateDetectsChangedPercentages(t *testing.T) {
	t.Parallel()

	metadata := json.RawMessage(`{
		"cli_version": "1.2.3",
		"subscription_usage": {
			"supported": true,
			"five_hour_percent": 18,
			"weekly_percent": 42
		}
	}`)
	fiveHourPercent := 19
	weeklyPercent := 42
	report := &protocol.RuntimeSubscriptionUsageReport{
		Supported:       true,
		FiveHourPercent: &fiveHourPercent,
		WeeklyPercent:   &weeklyPercent,
	}

	update := runtimeSubscriptionUsageUpdate(metadata, report)
	if !update.changed {
		t.Fatal("runtimeSubscriptionUsageUpdate() changed = false, want true")
	}
	if update.remove {
		t.Fatal("runtimeSubscriptionUsageUpdate() remove = true, want false")
	}
}
