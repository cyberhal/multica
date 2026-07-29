import { describe, expect, it } from "vitest";
import type { TaskMessagePayload } from "@multica/core/types";
import { getReviewSummary } from "./review-summary";

function review(content?: string, status?: string): TaskMessagePayload {
  return {
    task_id: "task",
    issue_id: "issue",
    seq: 1,
    type: "review",
    content,
    input: status ? { status } : undefined,
  };
}

describe("getReviewSummary", () => {
  it("uses the daemon-sanitized compact content", () => {
    expect(getReviewSummary(review("Codex Auto-review denied: unsafe", "denied"))).toBe(
      "Codex Auto-review denied: unsafe",
    );
  });

  it("keeps status-only and malformed events visible", () => {
    expect(getReviewSummary(review(undefined, "timeout"))).toBe("Codex Auto-review timeout");
    expect(getReviewSummary(review())).toBe("Codex Auto-review update");
  });
});
