import type { JevPick, RuntimeInfo, StaffedBy } from "../types";

/** What a planned step and a run's step both say of who chose the agent. */
type Staffed = {
  kind: string;
  staffedBy?: StaffedBy;
  staffedRuntime?: string;
  jev?: JevPick;
};

/** Breakdowns list the models first, then what no model chose. */
const order: StaffedBy[] = ["jev", "orchestrator", "fallback", "user", "rule"];

const byModel = (by?: StaffedBy) => by === "jev" || by === "orchestrator";

/** Who staffed a step: "Jev", the orchestrator's runtime, or the rest by name. */
function staffer(step: Staffed, runtimes: RuntimeInfo[]): string {
  if (step.staffedBy === "jev") return "Jev";
  if (step.staffedBy === "orchestrator")
    return (
      runtimes.find((runtime) => runtime.name === step.staffedRuntime)?.label ||
      step.staffedRuntime ||
      "orchestrator"
    );
  return step.staffedBy ?? "";
}

/**
 * The chip beside a step's rationale: "Jev 0.91", "Claude Code (Jev unsure:
 * 0.42)", or "fallback". A pick shows the agent's probability, as its
 * rationale does; an unsure one shows the confidence, which is what fell
 * under the floor. Null for a plan from before this was kept.
 */
export function staffingChip(step: Staffed, runtimes: RuntimeInfo[]) {
  if (!step.staffedBy) return null;
  const { jev } = step;
  let label = staffer(step, runtimes);
  if (jev?.unsure) {
    const unsure = (jev.confidence ?? 0).toFixed(2);
    label +=
      step.staffedBy === "jev"
        ? ` (unsure: ${unsure})`
        : ` (Jev unsure: ${unsure})`;
  } else if (step.staffedBy === "jev" && jev?.probability !== undefined) {
    label += ` ${jev.probability.toFixed(2)}`;
  }
  const tone: "green" | "warn" | "neutral" =
    step.staffedBy === "jev" && jev?.unsure
      ? "warn"
      : byModel(step.staffedBy)
        ? "green"
        : "neutral";
  return { label, tone, detail: jev ? pickDetail(jev) : undefined };
}

/** Everything the plan kept of Jev's answer, for the chip's tooltip. */
function pickDetail(jev: JevPick): string {
  return [
    jev.probability === undefined
      ? `${jev.agent}, the only agent that can serve the step`
      : `${jev.agent} ${jev.probability.toFixed(2)}`,
    jev.runnerUp &&
      `next ${jev.runnerUp} ${(jev.runnerUpProbability ?? 0).toFixed(2)}`,
    jev.confidence !== undefined && `confidence ${jev.confidence.toFixed(2)}`,
    jev.complexityConfidence !== undefined &&
      `complexity confidence ${jev.complexityConfidence.toFixed(2)}`,
    jev.model,
  ]
    .filter(Boolean)
    .join(" · ");
}

/**
 * Who staffed how many agent steps, such as "Jev 3 · Claude Code 1". Null
 * when any step does not say, as in a plan from before this was kept.
 */
export function staffingBreakdown(steps: Staffed[], runtimes: RuntimeInfo[]) {
  const agents = steps.filter((step) => step.kind === "agent");
  if (agents.length === 0 || agents.some((step) => !step.staffedBy))
    return null;
  const counts = new Map<string, number>();
  for (const by of order)
    for (const step of agents)
      if (step.staffedBy === by) {
        const name = staffer(step, runtimes);
        counts.set(name, (counts.get(name) ?? 0) + 1);
      }
  const tone: "green" | "neutral" = agents.some((step) =>
    byModel(step.staffedBy),
  )
    ? "green"
    : "neutral";
  return {
    label: [...counts].map(([name, count]) => `${name} ${count}`).join(" · "),
    tone,
  };
}
