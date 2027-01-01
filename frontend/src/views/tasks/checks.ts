import type { CheckTotals, WorkflowRun } from "../../types";

/** How a run's checks read at a glance: any failed, all passed, or neither yet. */
export function checksTone(totals: CheckTotals): "error" | "green" | "neutral" {
  if (totals.failed > 0) return "error";
  if (totals.passed === totals.total) return "green";
  return "neutral";
}

/** The run's stages that completed without a command to check the work with. */
export function nothingCheckedBy(run: Pick<WorkflowRun, "steps">): string[] {
  return (run.steps ?? [])
    .filter((step) => step.nothingChecked && step.state === "completed")
    .map((step) => step.title);
}
