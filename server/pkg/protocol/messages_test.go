package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRuntimeSubscriptionUsageReportKeepsAvailableZeroPercentage(t *testing.T) {
	t.Parallel()

	zero := 0
	data, err := json.Marshal(RuntimeSubscriptionUsageReport{
		Supported:       true,
		FiveHourPercent: &zero,
	})
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	body := string(data)
	if !strings.Contains(body, `"five_hour_percent":0`) {
		t.Fatalf("json.Marshal() = %s, want available zero percentage", body)
	}
	if strings.Contains(body, `"weekly_percent"`) {
		t.Fatalf("json.Marshal() = %s, want unavailable weekly window omitted", body)
	}
}
