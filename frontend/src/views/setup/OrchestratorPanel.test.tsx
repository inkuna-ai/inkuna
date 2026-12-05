import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import type { ConfigFile, ConfigOverride } from "../../types";
import { emptyConfigFile } from "../../types";
import { OrchestratorPanel } from "./OrchestratorPanel";
import { OverridesContext } from "./overrides";

// The panel inside a draft the way SetupView keeps one, so each edit can be
// read back from what would be saved.
function Harness({
  initial = emptyConfigFile,
  overrides = [],
  onChange,
}: {
  initial?: ConfigFile;
  overrides?: ConfigOverride[];
  onChange(file: ConfigFile): void;
}) {
  const [file, setFile] = useState<ConfigFile>(initial);
  return (
    <OverridesContext.Provider
      value={new Map(overrides.map((entry) => [entry.field, entry]))}
    >
      <OrchestratorPanel
        orchestrator={file.orchestrator}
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
