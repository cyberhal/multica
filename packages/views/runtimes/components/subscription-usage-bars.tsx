function UsageBar({
  shortLabel,
  label,
  value,
}: {
  shortLabel: string;
  label: string;
  value: number;
}) {
  return (
    <div className="grid grid-cols-[1.25rem_1fr_2rem] items-center gap-1">
      <span className="font-mono text-[10px] leading-none text-muted-foreground">
        {shortLabel}
      </span>
      <div
        role="progressbar"
        aria-label={`${label}: ${value}%`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={value}
        className="h-1 overflow-hidden rounded-full bg-muted"
      >
        <div
          className={`h-full rounded-full ${
            value >= 90 ? "bg-destructive" : "bg-primary/60"
          }`}
          style={{ width: `${value}%` }}
        />
      </div>
      <span className="text-right font-mono text-[10px] leading-none tabular-nums text-muted-foreground">
        {value}%
      </span>
    </div>
  );
}

export function SubscriptionUsageBars({
  fiveHourPercent,
  weeklyPercent,
  fiveHourLabel,
  weeklyLabel,
}: {
  fiveHourPercent?: number;
  weeklyPercent?: number;
  fiveHourLabel: string;
  weeklyLabel: string;
}) {
  return (
    <div className="grid w-full gap-1.5">
      {fiveHourPercent !== undefined && (
        <UsageBar
          shortLabel="5h"
          label={fiveHourLabel}
          value={fiveHourPercent}
        />
      )}
      {weeklyPercent !== undefined && (
        <UsageBar
          shortLabel="7d"
          label={weeklyLabel}
          value={weeklyPercent}
        />
      )}
    </div>
  );
}
