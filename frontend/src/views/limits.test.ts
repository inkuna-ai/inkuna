import { describe, expect, it } from "vitest";
import {
  limitLines,
  limitTime,
  microDollars,
  planLimitsSentence,
} from "./limits";

describe("run limits", () => {
  it("lists only the limits that are set, each with what the run used", () => {
    expect(
      limitLines(
        { activeTimeMs: 4 * 3_600_000, calls: 400 },
        { calls: 37, costMicros: 3_200_000 },
        { elapsedMs: 9_000_000, activeMs: 754_000 },
      ),
    ).toEqual([
      {
        name: "activeTime",
        label: "Active time",
        used: "12m 34s",
        max: "4h 0m",
      },
      { name: "calls", label: "Model calls", used: "37", max: "400" },
    ]);
    expect(limitLines(undefined, { calls: 3, costMicros: 0 })).toEqual([]);
  });

  it("shows a cost with unpriced calls as a floor, never as their cost being nothing", () => {
    const [cost] = limitLines(
      { costMicros: 20_000_000 },
      { calls: 9, costMicros: 3_200_000, unpriced: 2 },
    );
    expect(cost.used).toBe("≥$3.20");
    expect(cost.max).toBe("$20.00");
    expect(cost.note).toBe("2 calls have no known cost and are not counted");
    expect(
      limitLines({ costMicros: 1 }, { calls: 1, costMicros: 0, unpriced: 1 })[0]
        .note,
    ).toBe("1 call has no known cost and is not counted");
  });

  it("keeps a limit under a second in milliseconds, never as nothing", () => {
    expect(limitTime(250)).toBe("250ms");
    expect(limitTime(1)).toBe("1ms");
    expect(limitTime(1000)).toBe("1s");
    expect(planLimitsSentence({ activeTimeMs: 500 })).toBe(
      "A run of this plan stops at 500ms of active time.",
    );
    expect(
      limitLines({ activeTimeMs: 500 }, undefined, {
        elapsedMs: 900,
        activeMs: 420,
      })[0],
    ).toMatchObject({ used: "420ms", max: "500ms" });
  });

  it("says what a plan's runs stop at", () => {
    expect(
      planLimitsSentence({
        activeTimeMs: 5_400_000,
        calls: 400,
        costMicros: 2_500_000,
      }),
    ).toBe(
      "A run of this plan stops at 1h 30m of active time, 400 model calls, or $2.50 in cost, whichever it reaches first.",
    );
    expect(planLimitsSentence({ calls: 10 })).toBe(
      "A run of this plan stops at 10 model calls.",
    );
    expect(planLimitsSentence(undefined)).toBe("");
    expect(microDollars(20_410_000)).toBe("$20.41");
  });
});
