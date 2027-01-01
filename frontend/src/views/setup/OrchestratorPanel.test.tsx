import { fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import type { ConfigFile, ConfigOverride, JevStatus } from "../../types";
import { emptyConfigFile } from "../../types";
import { OrchestratorPanel } from "./OrchestratorPanel";
import { OverridesContext } from "./overrides";

// The panel inside a draft the way SetupView keeps one, so each edit can be
// read back from what would be saved.
function Harness({
  initial = emptyConfigFile,
  overrides = [],
  jev,
  onStoreKey,
  onChange,
}: {
  initial?: ConfigFile;
  overrides?: ConfigOverride[];
  jev?: JevStatus;
  onStoreKey?(value: string): Promise<boolean>;
  onChange(file: ConfigFile): void;
}) {
  const [file, setFile] = useState<ConfigFile>(initial);
  return (
    <OverridesContext.Provider
      value={new Map(overrides.map((entry) => [entry.field, entry]))}
    >
      <OrchestratorPanel
        orchestrator={file.orchestrator}
        jev={jev}
        onStoreKey={onStoreKey}
        update={(mutate) =>
          setFile((current) => {
            const draft: ConfigFile = JSON.parse(JSON.stringify(current));
            mutate(draft);
            onChange(draft);
            return draft;
          })
        }
      />
    </OverridesContext.Provider>
  );
}

const jevBox = () =>
  screen.getByRole("checkbox", {
    name: "Use Jev when a TypeSafe key is available",
  });

test("Jev is on by default and the checkbox turns it off and on", () => {
  const onChange = vi.fn();
  render(<Harness onChange={onChange} />);
  expect(jevBox()).toBeChecked();

  fireEvent.click(jevBox());
  expect(jevBox()).not.toBeChecked();
  expect(onChange).toHaveBeenLastCalledWith(
    expect.objectContaining({
      orchestrator: expect.objectContaining({ jev: { disabled: true } }),
    }),
  );

  // Turning it back on leaves nothing behind in inkuna.yaml.
  fireEvent.click(jevBox());
  expect(jevBox()).toBeChecked();
  expect(onChange.mock.lastCall?.[0].orchestrator.jev).toBeUndefined();
});

test("turning Jev on keeps its other settings", () => {
  const onChange = vi.fn();
  const initial: ConfigFile = {
    ...emptyConfigFile,
    orchestrator: {
      runtime: "claude",
      jev: { disabled: true, model: "jev-1.15.0", minConfidence: 0.8 },
    },
  };
  render(<Harness initial={initial} onChange={onChange} />);
  expect(jevBox()).not.toBeChecked();

  fireEvent.click(jevBox());
  expect(onChange.mock.lastCall?.[0].orchestrator.jev).toEqual({
    model: "jev-1.15.0",
    minConfidence: 0.8,
  });
});

test("an environment override locks the checkbox and says so", () => {
  render(
    <Harness
      onChange={vi.fn()}
      overrides={[
        {
          field: "orchestrator.jev.disabled",
          variable: "INKUNA_ORCHESTRATOR_JEV_DISABLED",
          value: "true",
        },
      ]}
    />,
  );
  expect(jevBox()).toBeDisabled();
  expect(
    screen.getByText("overridden by $INKUNA_ORCHESTRATOR_JEV_DISABLED=true"),
  ).toBeInTheDocument();
});

const status = (over: Partial<JevStatus>): JevStatus => ({
  state: "active",
  model: "jev-1.14.0",
  minConfidence: 0.7,
  defaultModel: "jev-1.14.0",
  defaultMinConfidence: 0.7,
  escalation: "claude",
  ...over,
});

const statusLine = () => screen.getByLabelText("Jev status");

test.each([
  [
    status({ keySource: "keychain" }),
    "Active",
    "Jev staffs first; unsure stages go to Claude Code. Key from the keychain.",
  ],
  [
    status({
      state: "off",
      keySource: "environment",
      detail: "Jev is turned off; the orchestrator staffs every stage",
    }),
    "Off",
    "Jev is turned off; the orchestrator staffs every stage. Key from the environment.",
  ],
  [status({ state: "missing" }), "Not set up", "add a TypeSafe API key"],
  [
    status({
      state: "rejected",
      keySource: "keychain",
      detail: "TypeSafe rejected the key in the doctor check",
      checkedAt: "2026-12-05T10:00:00Z",
    }),
    "Key rejected",
    /^TypeSafe rejected the key in the doctor check \(.+\)$/,
  ],
  [
    status({
      state: "unreachable",
      keySource: "environment",
      detail: "TypeSafe could not be reached in planning: HTTP 503",
    }),
    "Unreachable",
    "TypeSafe could not be reached in planning: HTTP 503",
  ],
  [
    status({ state: "refused", detail: "unknown model jev-9" }),
    "Request refused",
    "unknown model jev-9",
  ],
  [
    status({ state: "unreadable", detail: "keychain locked" }),
    "Key unreadable",
    "keychain locked",
  ],
] as const)("status %#: %s", (jev, badge, text) => {
  render(<Harness onChange={vi.fn()} jev={jev} />);
  expect(within(statusLine()).getByText(badge)).toBeInTheDocument();
  expect(within(statusLine()).getByText(text)).toBeInTheDocument();
});

test("not set up links to the key field", () => {
  render(
    <Harness
      onChange={vi.fn()}
      jev={status({ state: "missing" })}
      onStoreKey={vi.fn()}
    />,
  );
  fireEvent.click(screen.getByText("add a TypeSafe API key"));
  expect(screen.getByLabelText("TypeSafe API key")).toHaveFocus();
});

test("adding a key turns not set up into active, and the key is never shown", async () => {
  const key = "ts-panel-key-0123456789";
  function Stateful() {
    const [jev, setJev] = useState(status({ state: "missing" }));
    return (
      <Harness
        onChange={vi.fn()}
        jev={jev}
        onStoreKey={async (value) => {
          expect(value).toBe(key);
          setJev(status({ keySource: "keychain" }));
          return true;
        }}
      />
    );
  }
  const { container } = render(<Stateful />);
  expect(within(statusLine()).getByText("Not set up")).toBeInTheDocument();
  fireEvent.change(screen.getByLabelText("TypeSafe API key"), {
    target: { value: key },
  });
  fireEvent.click(
    screen.getByRole("button", { name: "Store key in keychain" }),
  );
  expect(await within(statusLine()).findByText("Active")).toBeInTheDocument();
  expect(screen.getByLabelText("TypeSafe API key")).toHaveValue("");
  expect(container.innerHTML).not.toContain(key);
});

test("the model and confidence floor are edited in inkuna.yaml's jev block", () => {
  const onChange = vi.fn();
  render(<Harness onChange={onChange} jev={status({})} />);
  expect(screen.getByLabelText("Jev model")).toHaveAttribute(
    "placeholder",
    "jev-1.14.0",
  );
  fireEvent.change(screen.getByLabelText("Jev model"), {
    target: { value: "jev-1.15.0" },
  });
  fireEvent.change(screen.getByLabelText("Jev confidence floor"), {
    target: { value: "0.85" },
  });
  expect(onChange.mock.lastCall?.[0].orchestrator.jev).toEqual({
    model: "jev-1.15.0",
    minConfidence: 0.85,
  });

  // Clearing both leaves nothing behind.
  fireEvent.change(screen.getByLabelText("Jev model"), {
    target: { value: "" },
  });
  fireEvent.change(screen.getByLabelText("Jev confidence floor"), {
    target: { value: "" },
  });
  expect(onChange.mock.lastCall?.[0].orchestrator.jev).toBeUndefined();
});

test("an environment override locks the tuning fields and says so", () => {
  render(
    <Harness
      onChange={vi.fn()}
      overrides={[
        {
          field: "orchestrator.jev.minConfidence",
          variable: "INKUNA_TEST_FLOOR",
          value: "0.9",
        },
      ]}
    />,
  );
  expect(screen.getByLabelText("Jev confidence floor")).toBeDisabled();
  expect(
    screen.getByText("overridden by $INKUNA_TEST_FLOOR=0.9"),
  ).toBeInTheDocument();
});

test("the model is said to be unused only when no runtime is set anywhere", () => {
  const initial: ConfigFile = {
    ...emptyConfigFile,
    orchestrator: { ...emptyConfigFile.orchestrator, model: "a-model" },
  };
  const unused = /Not used until a runtime is chosen/;
  const { unmount } = render(<Harness initial={initial} onChange={vi.fn()} />);
  expect(screen.getByText(unused)).toBeInTheDocument();
  unmount();

  render(
    <Harness
      initial={initial}
      overrides={[
        {
          field: "orchestrator.runtime",
          variable: "INKUNA_ORCHESTRATOR_RUNTIME",
          value: "codex",
        },
      ]}
      onChange={vi.fn()}
    />,
  );
  expect(screen.queryByText(unused)).not.toBeInTheDocument();
});
