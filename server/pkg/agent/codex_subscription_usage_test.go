package agent

import (
	"encoding/json"
	"testing"
)

func TestParseCodexSubscriptionUsageMatchesWindowsByDuration(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{
		"rateLimits": {
			"planType": "plus",
			"primary": {
				"usedPercent": 64,
				"windowDurationMins": 10080
			},
			"secondary": {
				"usedPercent": 27,
				"windowDurationMins": 300
			}
		}
	}`)

	usage, supported, err := parseCodexSubscriptionUsage(raw)
	if err != nil {
		t.Fatalf("parseCodexSubscriptionUsage() error = %v", err)
	}
	if !supported {
		t.Fatal("parseCodexSubscriptionUsage() supported = false, want true")
	}
	if usage.FiveHourPercent == nil || *usage.FiveHourPercent != 27 {
		t.Errorf("FiveHourPercent = %v, want 27", usage.FiveHourPercent)
	}
	if usage.WeeklyPercent == nil || *usage.WeeklyPercent != 64 {
		t.Errorf("WeeklyPercent = %v, want 64", usage.WeeklyPercent)
	}
}

func TestParseCodexSubscriptionUsageKeepsAvailableWeeklyWindow(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{
		"rateLimits": {
			"planType": "pro",
			"primary": {
				"usedPercent": 47,
				"windowDurationMins": 10080
			},
			"secondary": null
		}
	}`)

	usage, supported, err := parseCodexSubscriptionUsage(raw)
	if err != nil {
		t.Fatalf("parseCodexSubscriptionUsage() error = %v", err)
	}
	if !supported {
		t.Fatal("parseCodexSubscriptionUsage() supported = false, want true")
	}
	if usage.FiveHourPercent != nil {
		t.Errorf("FiveHourPercent = %v, want unavailable", usage.FiveHourPercent)
	}
	if usage.WeeklyPercent == nil || *usage.WeeklyPercent != 47 {
		t.Errorf("WeeklyPercent = %v, want 47", usage.WeeklyPercent)
	}
}
