import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import {
  builtInRuntimes,
  type AppDefaults,
  type JevPick,
  type WorkflowNode,
  type WorkflowPlan,
} from "../types";
import { staffingBreakdown, staffingChip } from "./staffing";
import { WorkflowView } from "./WorkflowView";

const pick = (over: Partial<JevPick> = {}): JevPick => ({
  agent: "implementer",
  probability: 0.91,
  confidence: 0.88,
  runnerUp: "test-writer",
  runnerUpProbability: 0.05,
  complexityConfidence: 0.8,
  model: "jev-1.14.0",
  ...over,
});

const step = (over: Partial<WorkflowNode> = {}): WorkflowNode => ({
  id: "worker",
  title: "Implement request",
  kind: "agent",
  agent: "implementer",
  runtime: "claude",
  complexity: { score: 5, rationale: "ordinary" },
  permission: "worktree-write",
  budget: { wallTimeSeconds: 1800 },
  metadata: { assignment: "the rationale" },
  ...over,
});

const unsure = pick({ confidence: 0.42, probability: 0.5, unsure: true });

describe("staffingChip", () => {
  it.each([
    [{ staffedBy: "jev", jev: pick() }, "Jev 0.91", "green"],
    [{ staffedBy: "jev", jev: unsure }, "Jev (unsure: 0.42)", "warn"],
    // Only one agent could serve the step, so there is no number.
    [
      { staffedBy: "jev", jev: { agent: "implementer", model: "jev-1.14.0" } },
      "Jev",
      "green",
    ],
    [
      { staffedBy: "orchestrator", staffedRuntime: "claude", jev: unsure },
      "Claude Code (Jev unsure: 0.42)",
      "green",
    ],
    [
      { staffedBy: "orchestrator", staffedRuntime: "claude" },
      "Claude Code",
      "green",
    ],
    // A runtime no longer declared keeps its name.
    [{ staffedBy: "orchestrator", staffedRuntime: "gone" }, "gone", "green"],
    [{ staffedBy: "fallback" }, "fallback", "neutral"],
    [{ staffedBy: "rule" }, "rule", "neutral"],
    [{ staffedBy: "user" }, "user", "neutral"],
  ] as [Partial<WorkflowNode>, string, string][])(
    "%j reads %s",
    (over, label, tone) => {
      expect(staffingChip(step(over), builtInRuntimes)).toMatchObject({
        label,
        tone,
      });
    },
  );

  it("keeps the rest of Jev's answer for the tooltip", () => {
    expect(
      staffingChip(step({ staffedBy: "jev", jev: pick() }), [])?.detail,
    ).toBe(
      "implementer 0.91 · next test-writer 0.05 · confidence 0.88 · complexity confidence 0.80 · jev-1.14.0",
    );
  });

  it("is absent for a plan that does not say", () => {
    expect(staffingChip(step(), [])).toBeNull();
  });
});

describe("staffingBreakdown", () => {
  it("counts the agent steps, models first", () => {
    expect(
      staffingBreakdown(
        [
          step({ staffedBy: "rule" }),
          step({ staffedBy: "orchestrator", staffedRuntime: "claude" }),
          step({ staffedBy: "jev", jev: pick() }),
          step({ staffedBy: "jev", jev: unsure }),
          step({ kind: "approval" }),
        ],
        builtInRuntimes,
      ),
    ).toEqual({ label: "Jev 2 · Claude Code 1 · rule 1", tone: "green" });
    expect(staffingBreakdown([step({ staffedBy: "fallback" })], [])).toEqual({
      label: "fallback 1",
      tone: "neutral",
    });
  });

  it("is absent when a step does not say, or there is none", () => {
    expect(staffingBreakdown([step({ staffedBy: "user" }), step()], [])).toBe(
      null,
    );
    expect(staffingBreakdown([step({ kind: "approval" })], [])).toBeNull();
  });
});

describe("the approval screen", () => {
  const defaults: AppDefaults = {
    maxConcurrency: 2,
    planningSeconds: 300,
    workerSeconds: 1800,
    verifierSeconds: 900,
    approvalSeconds: 900,
    routingPolicy: { version: 1, bands: {} },
  };
  const plan = (steps: WorkflowNode[], orchestrated = true): WorkflowPlan => ({
    project: {
      id: "project",
      name: "Inkuna",
      repository: "/tmp/inkuna",
      defaultRuntime: "claude",
      createdAt: "2026-01-01T00:00:00Z",
    },
    task: {
      version: 1,
      id: "task",
      kind: "implementation",
      objective: "Fix cancellation",
      source: { kind: "request" },
      acceptanceCriteria: [],
      repository: "/tmp/inkuna",
      priority: 1,
      budget: { wallTimeSeconds: 1800 },
    },
    workflow: {
      version: 1,
      id: "workflow",
      taskId: "task",
      defaultRuntime: "claude",
      maxConcurrency: 1,
      createdAt: "2026-01-01T00:00:00Z",
      orchestrated,
      steps,
    },
    orchestrated,
    candidates: ["implementer", "test-writer"].map((name) => ({
      name,
      description: name,
      permission: "worktree-write",
      source: "builtin",
    })),
  });
  const show = (shown: WorkflowPlan) =>
    render(<WorkflowView defaults={defaults} plan={shown} onRun={vi.fn()} />);
  const rationale = () =>
    screen.getByText("the rationale", { selector: "td", exact: false });

  afterEach(() => {
    cleanup();
    delete window.go;
  });

  it("shows who staffed a step beside its rationale, and follows an edit", async () => {
    window.go = {
      app: {
        Service: {
          // Go marks the step the user's and drops Jev's numbers.
          ReviseWorkflow: async (json: string) => {
            const workflow = JSON.parse(json);
            workflow.steps[0].staffedBy = "user";
            delete workflow.steps[0].jev;
            return workflow;
          },
        },
      },
    } as unknown as Window["go"];
    show(plan([step({ staffedBy: "jev", jev: pick() })]));
    expect(within(rationale()).getByText("Jev 0.91")).toBeInTheDocument();
    expect(screen.getByTitle("Who chose the agents")).toHaveTextContent(
      "Jev 1",
    );

    fireEvent.change(screen.getByLabelText("Agent for Implement request"), {
      target: { value: "test-writer" },
    });
    expect(await screen.findByText("user 1")).toBeInTheDocument();
    expect(within(rationale()).getByText("user")).toBeInTheDocument();
    expect(screen.queryByText("Jev 0.91")).not.toBeInTheDocument();
  });

  it.each([
    [true, "orchestrated"],
    [false, "deterministic staffing"],
  ])("leaves a plan from before this as it was: %s", (orchestrated, label) => {
    show(plan([step()], orchestrated));
    expect(screen.getByText(label)).toBeInTheDocument();
    expect(rationale().textContent).toBe("the rationale");
  });
});
