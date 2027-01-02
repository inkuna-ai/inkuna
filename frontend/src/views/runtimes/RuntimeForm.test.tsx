import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { RuntimeDraft } from "./draft";
import { RuntimeForm } from "./RuntimeForm";

function renderForm(draft: RuntimeDraft) {
  const onSave = vi.fn<(draft: RuntimeDraft) => Promise<void>>(async () => {});
  render(
    <RuntimeForm
      draft={draft}
      taken={[]}
      secrets={[]}
      onCancel={() => {}}
      onSave={onSave}
    />,
  );
  return onSave;
}

describe("RuntimeForm", () => {
  it("lets a built-in adapter load the user's own CLI setup, off by default", async () => {
    const onSave = renderForm({
      name: "codex",
      isNew: false,
      builtIn: true,
      config: { binary: "codex" },
    });
    const own = screen.getByLabelText("Load my own CLI setup in workers");
    expect(own).not.toBeChecked();
    fireEvent.click(own);
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave.mock.calls[0][0].config).toEqual({
      binary: "codex",
      userConfig: true,
    });

    // Unticking leaves the field out, as inkuna.yaml does when it is off.
    fireEvent.click(own);
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2));
    expect(onSave.mock.calls[1][0].config).toEqual({ binary: "codex" });
  });

  it("keeps the choice across adapters and drops it for a template", () => {
    renderForm({ name: "work", isNew: true, builtIn: false, config: {} });
    expect(
      screen.queryByLabelText("Load my own CLI setup in workers"),
    ).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "claude" },
    });
    fireEvent.click(screen.getByLabelText("Load my own CLI setup in workers"));
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "copilot" },
    });
    expect(
      screen.getByLabelText("Load my own CLI setup in workers"),
    ).toBeChecked();
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "" },
    });
    expect(
      screen.queryByLabelText("Load my own CLI setup in workers"),
    ).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "codex" },
    });
    expect(
      screen.getByLabelText("Load my own CLI setup in workers"),
    ).not.toBeChecked();
  });

  it("offers Antigravity, and shows why Go refuses what it cannot take", async () => {
    const onSave = renderForm({
      name: "work",
      isNew: true,
      builtIn: false,
      config: {},
    });
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "antigravity" },
    });
    // The CLI is not named after the runtime.
    expect(screen.getByLabelText("Runtime binary")).toHaveAttribute(
      "placeholder",
      "agy",
    );
    const own = screen.getByLabelText("Load my own CLI setup in workers");
    fireEvent.click(own);
    onSave.mockRejectedValueOnce(
      new Error("userConfig is not supported on the antigravity adapter"),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "userConfig is not supported on the antigravity adapter",
    );
    fireEvent.click(own);
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2));
    expect(onSave.mock.calls[1][0].config).toEqual({ preset: "antigravity" });
  });

  it("reads a template's output as Antigravity's events", async () => {
    const onSave = renderForm({
      name: "work",
      isNew: true,
      builtIn: false,
      config: { binary: "agy", readOnlyArgs: ["--mode=plan"] },
    });
    fireEvent.change(screen.getByLabelText("Output format"), {
      target: { value: "antigravity-stream-json" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave.mock.calls[0][0].config.output).toBe(
      "antigravity-stream-json",
    );
  });

  it("offers Grok Build, and shows why Go refuses what it cannot take", async () => {
    const onSave = renderForm({
      name: "work",
      isNew: true,
      builtIn: false,
      config: {},
    });
    fireEvent.change(screen.getByLabelText("Start from"), {
      target: { value: "grok" },
    });
    expect(screen.getByLabelText("Runtime binary")).toHaveAttribute(
      "placeholder",
      "grok",
    );
    const own = screen.getByLabelText("Load my own CLI setup in workers");
    fireEvent.click(own);
    onSave.mockRejectedValueOnce(
      new Error("userConfig is not supported on the grok adapter"),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "userConfig is not supported on the grok adapter",
    );
    fireEvent.click(own);
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(2));
    expect(onSave.mock.calls[1][0].config).toEqual({ preset: "grok" });
  });

  it("reads a template's output as Grok Build's events", async () => {
    const onSave = renderForm({
      name: "work",
      isNew: true,
      builtIn: false,
      config: {
        binary: "grok",
        readOnlyArgs: ["--permission-mode", "dontAsk"],
      },
    });
    fireEvent.change(screen.getByLabelText("Output format"), {
      target: { value: "grok-streaming-json" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave.mock.calls[0][0].config.output).toBe("grok-streaming-json");
  });
});
