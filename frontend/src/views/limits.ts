import type { RunLimits, RunTime, RunUse } from "../types";
import { callTime } from "./cost";
import { dollars } from "./usage";

/** Dollars from millionths of a dollar, as Go keeps every cost. */
export function microDollars(micros = 0): string {
  return dollars(micros / 10_000);
}

/**
 * A run's active time, or its limit, to the second, and in milliseconds
 * under one, since Go keeps a limit as small as 1ms and holds a run to it.
 */
export function limitTime(ms: number): string {
  return ms < 1000 ? `${ms}ms` : callTime(ms);
}

/** One of a run's limits beside what the run has used of it. */
export interface LimitLine {
  name: "activeTime" | "calls" | "cost";
  label: string;
  /** What the run used, when it is known; a plan's screen has none yet. */
  used?: string;
  max: string;
  /** Why the figure is a floor, when it is one. */
  note?: string;
}

/**
 * The limits that are set, in the order Go checks them, each with what the
 * run used of it. A cost with calls Go could not price is shown as a floor,
 * never as if they cost nothing.
 */
export function limitLines(
  limits?: RunLimits,
  used?: RunUse,
  time?: RunTime,
): LimitLine[] {
  const lines: LimitLine[] = [];
  if (limits?.activeTimeMs) {
    lines.push({
      name: "activeTime",
      label: "Active time",
      used: time ? limitTime(time.activeMs) : undefined,
      max: limitTime(limits.activeTimeMs),
    });
  }
  if (limits?.calls) {
    lines.push({
      name: "calls",
      label: "Model calls",
      used: used ? String(used.calls) : undefined,
      max: String(limits.calls),
    });
  }
  if (limits?.costMicros) {
    const unpriced = used?.unpriced ?? 0;
    lines.push({
      name: "cost",
      label: "Cost",
      used: used
        ? `${unpriced > 0 ? "≥" : ""}${microDollars(used.costMicros)}`
        : undefined,
      max: microDollars(limits.costMicros),
      note:
        unpriced > 0
          ? `${unpriced} ${unpriced === 1 ? "call has" : "calls have"} no known cost and ${unpriced === 1 ? "is" : "are"} not counted`
          : undefined,
    });
  }
  return lines;
}

/** A plan's limits as one sentence for its approval screen. */
export function planLimitsSentence(limits?: RunLimits): string {
  const parts = limitLines(limits).map((line) => {
    switch (line.name) {
      case "activeTime":
        return `${line.max} of active time`;
      case "calls":
        return `${line.max} model calls`;
      default:
        return `${line.max} in cost`;
    }
  });
  if (parts.length === 0) return "";
  if (parts.length === 1) return `A run of this plan stops at ${parts[0]}.`;
  return `A run of this plan stops at ${parts.slice(0, -1).join(", ")}, or ${parts.at(-1)}, whichever it reaches first.`;
}
