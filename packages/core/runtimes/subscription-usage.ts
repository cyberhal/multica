import { z } from "zod";
import type { AgentRuntime } from "../types/agent";

const SubscriptionPercentSchema = z.number().int().min(0).max(100);

const RuntimeSubscriptionUsageSchema = z
  .object({
    supported: z.literal(true),
    five_hour_percent: SubscriptionPercentSchema.optional(),
    weekly_percent: SubscriptionPercentSchema.optional(),
  })
  .refine(
    (value) =>
      value.five_hour_percent !== undefined ||
      value.weekly_percent !== undefined,
  )
  .transform((value) => ({
    fiveHourPercent: value.five_hour_percent,
    weeklyPercent: value.weekly_percent,
  }));

export type RuntimeSubscriptionUsage = z.output<
  typeof RuntimeSubscriptionUsageSchema
>;

export function runtimeSubscriptionUsage(
  runtime: Pick<AgentRuntime, "metadata"> | null | undefined,
): RuntimeSubscriptionUsage | null {
  const parsed = RuntimeSubscriptionUsageSchema.safeParse(
    runtime?.metadata.subscription_usage,
  );
  return parsed.success ? parsed.data : null;
}
