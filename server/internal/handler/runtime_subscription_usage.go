package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const runtimeSubscriptionUsageMetadataKey = "subscription_usage"

type runtimeSubscriptionUsageMutation struct {
	changed bool
	remove  bool
	value   json.RawMessage
}

func runtimeSubscriptionUsageUpdate(metadata json.RawMessage, report *protocol.RuntimeSubscriptionUsageReport) runtimeSubscriptionUsageMutation {
	if report == nil {
		return runtimeSubscriptionUsageMutation{}
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &fields); err != nil || fields == nil {
		fields = make(map[string]json.RawMessage)
	}
	current, exists := fields[runtimeSubscriptionUsageMetadataKey]
	if !report.Supported {
		return runtimeSubscriptionUsageMutation{changed: exists, remove: exists}
	}

	value, err := json.Marshal(report)
	if err != nil {
		return runtimeSubscriptionUsageMutation{}
	}
	return runtimeSubscriptionUsageMutation{
		changed: !exists || !jsonBytesEqual(current, value),
		value:   value,
	}
}

func jsonBytesEqual(left, right []byte) bool {
	var leftValue, rightValue any
	if json.Unmarshal(left, &leftValue) != nil || json.Unmarshal(right, &rightValue) != nil {
		return bytes.Equal(left, right)
	}
	leftNormalized, _ := json.Marshal(leftValue)
	rightNormalized, _ := json.Marshal(rightValue)
	return bytes.Equal(leftNormalized, rightNormalized)
}

func (h *Handler) recordRuntimeSubscriptionUsage(ctx context.Context, rt db.AgentRuntime, report *protocol.RuntimeSubscriptionUsageReport) {
	update := runtimeSubscriptionUsageUpdate(rt.Metadata, report)
	if !update.changed {
		return
	}

	var err error
	if update.remove {
		err = h.Queries.ClearAgentRuntimeSubscriptionUsage(ctx, rt.ID)
	} else {
		err = h.Queries.SetAgentRuntimeSubscriptionUsage(ctx, db.SetAgentRuntimeSubscriptionUsageParams{
			ID:    rt.ID,
			Usage: update.value,
		})
	}
	if err != nil {
		slog.Warn("record runtime subscription usage failed",
			"runtime_id", uuidToString(rt.ID),
			"error", err)
		return
	}

	h.publish(protocol.EventDaemonRegister, uuidToString(rt.WorkspaceID), "system", "", map[string]any{
		"action":     "subscription_usage",
		"runtime_id": uuidToString(rt.ID),
	})
}
