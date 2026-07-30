package daemon

import (
	"context"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const subscriptionUsageRefreshInterval = 5 * time.Minute

func (d *Daemon) subscriptionUsageLoop(ctx context.Context) {
	d.refreshCodexSubscriptionUsage(ctx)

	ticker := time.NewTicker(subscriptionUsageRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.refreshCodexSubscriptionUsage(ctx)
		}
	}
}

func (d *Daemon) refreshCodexSubscriptionUsage(ctx context.Context) {
	entry, ok := d.agents()["codex"]
	if !ok {
		return
	}
	entry, _ = d.resolveAgentEntry(ctx, "codex", entry)

	usage, supported, err := agent.ReadCodexSubscriptionUsage(ctx, entry.Path)
	if err != nil {
		if ctx.Err() == nil {
			d.logger.Debug("codex subscription usage probe failed", "error", err)
		}
		return
	}

	d.subscriptionUsage.Store(&protocol.RuntimeSubscriptionUsageReport{
		Supported:       supported,
		FiveHourPercent: usage.FiveHourPercent,
		WeeklyPercent:   usage.WeeklyPercent,
	})
}

func (d *Daemon) subscriptionUsageReportForRuntime(runtimeID string) *protocol.RuntimeSubscriptionUsageReport {
	d.mu.Lock()
	runtime, ok := d.runtimeIndex[runtimeID]
	d.mu.Unlock()
	if !ok || runtime.Provider != "codex" || runtime.ProfileID != "" {
		return nil
	}

	report := d.subscriptionUsage.Load()
	if report == nil {
		return nil
	}
	copy := *report
	return &copy
}
