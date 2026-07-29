import type { TaskMessagePayload } from "@multica/core/types";

export function getReviewSummary(item: TaskMessagePayload): string {
  const content = item.content?.trim();
  if (content) return content;
  const status = item.input?.status;
  return typeof status === "string" && status.trim()
    ? `Codex Auto-review ${status.trim()}`
    : "Codex Auto-review update";
}
