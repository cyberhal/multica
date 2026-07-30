import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { SubscriptionUsageBars } from "./subscription-usage-bars";

describe("SubscriptionUsageBars", () => {
  it("shows both subscription windows as labelled percentages", () => {
    render(
      <SubscriptionUsageBars
        fiveHourPercent={28}
        weeklyPercent={73}
        fiveHourLabel="5-hour limit"
        weeklyLabel="Weekly limit"
      />,
    );

    expect(
      screen.getByRole("progressbar", { name: "5-hour limit: 28%" }),
    ).toHaveAttribute("aria-valuenow", "28");
    expect(
      screen.getByRole("progressbar", { name: "Weekly limit: 73%" }),
    ).toHaveAttribute("aria-valuenow", "73");
  });

  it("shows the weekly window without inventing a missing 5-hour value", () => {
    render(
      <SubscriptionUsageBars
        weeklyPercent={47}
        fiveHourLabel="5-hour limit"
        weeklyLabel="Weekly limit"
      />,
    );

    expect(
      screen.queryByRole("progressbar", { name: /5-hour limit/ }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("progressbar", { name: "Weekly limit: 47%" }),
    ).toHaveAttribute("aria-valuenow", "47");
  });
});
