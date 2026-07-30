import { describe, expect, it } from "vitest";
import { runtimeSubscriptionUsage } from "./subscription-usage";

describe("runtimeSubscriptionUsage", () => {
  it("returns a validated subscription quota snapshot", () => {
    const runtime = {
      metadata: {
        subscription_usage: {
          supported: true,
          five_hour_percent: 28,
          weekly_percent: 73,
        },
      },
    };

    expect(runtimeSubscriptionUsage(runtime)).toEqual({
      fiveHourPercent: 28,
      weeklyPercent: 73,
    });
  });

  it("keeps an available weekly window when the 5-hour window is absent", () => {
    const runtime = {
      metadata: {
        subscription_usage: {
          supported: true,
          weekly_percent: 47,
        },
      },
    };

    expect(runtimeSubscriptionUsage(runtime)).toEqual({
      fiveHourPercent: undefined,
      weeklyPercent: 47,
    });
  });
});
