import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { WorkflowRun } from "../../types";
import { LimitsPanel } from "./LimitsPanel";

const run: WorkflowRun = {
  id: "run-1",
  workflowId: "workflow-1",
  taskId: "task-1",
  state: "failed",
  title: "Fix the login crash",
  startedAt: "2026-12-21T09:00:00Z",
  events: [],
};

describe("LimitsPanel", () => {
  it("shows nothing for a run without limits", () => {
    const { container } = render(<LimitsPanel run={run} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("shows each limit with what the run used, the one it reached, and a cost floor", () => {
    render(
      <LimitsPanel
        run={{
          ...run,
          limits: { calls: 400, costMicros: 20_000_000 },
          used: { calls: 37, costMicros: 20_410_000, unpriced: 2 },
          limited: {
            name: "cost",
            max: 20_000_000,
            used: 20_410_000,
            unpriced: 2,
          },
        }}
      />,
    );
    expect(screen.getByText("37 of 400")).toBeInTheDocument();
    expect(screen.getByText("Model calls")).toBeInTheDocument();
    expect(screen.getByText("≥$20.41 of $20.00")).toBeInTheDocument();
    expect(screen.getByText("Cost: reached")).toBeInTheDocument();
    expect(
      screen.getByText(
        "The cost is a floor: 2 calls have no known cost and are not counted.",
      ),
    ).toBeInTheDocument();
  });
});
