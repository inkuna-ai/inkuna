import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import {
  emptyConfigFile,
  type ConfigurationInfo,
  type JevStatus,
} from "../types";
import { SetupView } from "./SetupView";

// The panels keep the bridge's own outside the app, which answer with preview
// data; only the configuration is this test's.
const getConfiguration = vi.hoisted(() => vi.fn());
const getCapabilities = vi.hoisted(() => vi.fn());
const validateConfiguration = vi.hoisted(() => vi.fn());
const saveConfiguration = vi.hoisted(() => vi.fn());
const saveTypeSafeKey = vi.hoisted(() => vi.fn());
vi.mock("../bridge", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../bridge")>()),
  getConfiguration,
  getCapabilities,
  validateConfiguration,
  saveConfiguration,
  saveTypeSafeKey,
}));

const configuration: ConfigurationInfo = {
  path: "/home/me/.config/inkuna/inkuna.yaml",
  exists: true,
  dataDir: "/home/me/.local/share/inkuna",
  file: emptyConfigFile,
  secrets: [],
  build: {
    version: "v0.4.0-2-g297037d-dirty",
    commit: "297037d0c5e1b2a3f4d5e6f708192a3b4c5d6e7f",
  },
};

describe("SetupView", () => {
  it("says which build is running", async () => {
    getConfiguration.mockResolvedValue(configuration);
    getCapabilities.mockResolvedValue({
      product: { name: "Inkuna", version: "v0.4.0", inkuna: true },
      capabilities: [],
    });
    render(<SetupView onSaved={() => {}} />);
    expect(
      await screen.findByText(
        "Inkuna v0.4.0-2-g297037d-dirty · commit 297037d0c5e1b2a3f4d5e6f708192a3b4c5d6e7f",
      ),
    ).toBeInTheDocument();
  });

  it("names a product that embeds Inkuna and what its extensions add", async () => {
    getConfiguration.mockResolvedValue(configuration);
    getCapabilities.mockResolvedValue({
      product: { name: "Acme Desk", version: "2.1.0", inkuna: false },
      capabilities: [
        { id: "audit.records", label: "Audit records", extension: "audit" },
        {
          id: "acme-sso.sign-in",
          label: "Single sign-on",
          extension: "acme-sso",
        },
      ],
    });
    render(<SetupView onSaved={() => {}} />);
    expect(await screen.findByText("Acme Desk 2.1.0")).toBeInTheDocument();
    expect(
      screen.getByText("extensions add Audit records, Single sign-on"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/^Inkuna v0\.4\.0-2-g297037d-dirty · commit/),
    ).toBeInTheDocument();
  });

  it("names no other product for Inkuna's own build", async () => {
    getConfiguration.mockResolvedValue(configuration);
    getCapabilities.mockResolvedValue({
      product: { name: "Inkuna", version: "v0.4.0", inkuna: true },
      capabilities: null,
    });
    render(<SetupView onSaved={() => {}} />);
    await screen.findByText(/^Inkuna v0\.4\.0-2-g297037d-dirty/);
    expect(screen.queryByText(/extensions add/)).not.toBeInTheDocument();
    expect(screen.queryByText("Inkuna v0.4.0")).not.toBeInTheDocument();
  });
});

describe("SetupView and Jev", () => {
  const jev = (over: Partial<JevStatus>): JevStatus => ({
    state: "active",
    keySource: "keychain",
    model: "jev-1.14.0",
    minConfidence: 0.7,
    defaultModel: "jev-1.14.0",
    defaultMinConfidence: 0.7,
    escalation: "claude",
    ...over,
  });
  const statusLine = () => screen.findByLabelText("Jev status");

  beforeEach(() => {
    getCapabilities.mockResolvedValue({
      product: { name: "Inkuna", version: "v0.4.0", inkuna: true },
      capabilities: [],
    });
  });
  afterEach(() => {
    cleanup();
    vi.resetAllMocks();
  });

  it("keeps the opt-out through SaveConfiguration", async () => {
    getConfiguration.mockResolvedValue({ ...configuration, jev: jev({}) });
    validateConfiguration.mockResolvedValue([]);
    saveConfiguration.mockImplementation(async (encoded: string) => ({
      ...configuration,
      file: JSON.parse(encoded),
      jev: jev({
        state: "off",
        detail: "Jev is turned off; the orchestrator staffs every stage",
      }),
    }));
    render(<SetupView onSaved={() => {}} />);
    expect(
      await within(await statusLine()).findByText("Active"),
    ).toBeInTheDocument();

    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Use Jev when a TypeSafe key is available",
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save configuration" }));

    expect(
      await within(await statusLine()).findByText("Off"),
    ).toBeInTheDocument();
    const saved = JSON.parse(saveConfiguration.mock.lastCall?.[0] as string);
    expect(saved.orchestrator.jev).toEqual({ disabled: true });
    expect(
      screen.getByRole("checkbox", {
        name: "Use Jev when a TypeSafe key is available",
      }),
    ).not.toBeChecked();
  });

  it("stores a key through Go and shows what TypeSafe said", async () => {
    getConfiguration.mockResolvedValue({
      ...configuration,
      jev: jev({ state: "missing", keySource: undefined }),
    });
    saveTypeSafeKey.mockResolvedValue({ ...configuration, jev: jev({}) });
    render(<SetupView onSaved={() => {}} />);
    expect(
      await within(await statusLine()).findByText("Not set up"),
    ).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("TypeSafe API key"), {
      target: { value: "ts-view-key-0123456789" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Store key in keychain" }),
    );

    expect(
      await within(await statusLine()).findByText("Active"),
    ).toBeInTheDocument();
    expect(saveTypeSafeKey).toHaveBeenCalledWith("ts-view-key-0123456789");
    expect(
      screen.getByText("Stored TYPESAFE_API_KEY in the keychain"),
    ).toBeInTheDocument();
  });
});
