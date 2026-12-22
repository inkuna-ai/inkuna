import type { WorkflowRun } from "../../types";
import { Metric, Metrics } from "../common";
import { limitLines } from "../limits";
import { SubHeading } from "./shared";

/**
 * The run's limits beside what it has used of each, as Go counts them. The
 * run's error already says which limit stopped it; this shows how near the
 * others were.
 */
export function LimitsPanel({ run }: { run: WorkflowRun }) {
  const lines = limitLines(run.limits, run.used, run.time);
  if (lines.length === 0) return null;
  const notes = lines.flatMap((line) => (line.note ? [line.note] : []));
  return (
    <section className="mt-6 grid min-w-0 gap-3" aria-label="Run limits">
      <SubHeading>Run limits</SubHeading>
      <div className="min-w-0 [&_strong]:text-lg">
        <Metrics flush>
          {lines.map((line) => (
            <Metric
              key={line.name}
              value={`${line.used ?? "—"} of ${line.max}`}
              label={
                run.limited?.name === line.name
                  ? `${line.label}: reached`
                  : line.label
              }
            />
          ))}
        </Metrics>
      </div>
      {notes.map((note) => (
        <p key={note} className="m-0 text-[11px] text-muted">
          The cost is a floor: {note}.
        </p>
      ))}
    </section>
  );
}
