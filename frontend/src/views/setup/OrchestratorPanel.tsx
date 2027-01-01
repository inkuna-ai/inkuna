import { useEffect, useRef, useState } from "react";
import { openExternal } from "../../bridge";
import { formatTime } from "../../format";
import type { ConfigFile, JevStatus, Runtime, RuntimeInfo } from "../../types";
import { Button, Chip, inputClass } from "../common";
import { RuntimeOptions } from "../runtimes/RuntimeOptions";
import { useRuntimes } from "../runtimes/useRuntimes";
import { useOverride } from "./overrides";
import {
  CheckRow,
  LinkButton,
  NumberInput,
  Setting,
  SetupPanel,
  TextSetting,
  formGridClass,
  type UpdateConfig,
} from "./shared";

const typesafeConsole = "https://console.typesafe.ai";

export function OrchestratorPanel({
  orchestrator,
  update,
  jev,
  saving = false,
  onStoreKey,
  onRemoveKey,
}: {
  orchestrator: ConfigFile["orchestrator"];
  update: UpdateConfig;
  /** Jev's status from Go, for the saved configuration. */
  jev?: JevStatus;
  saving?: boolean;
  /** Stores TYPESAFE_API_KEY; resolves true once it is in the keychain. */
  onStoreKey?(value: string): Promise<boolean>;
  /** Removes TYPESAFE_API_KEY from the keychain. */
  onRemoveKey?(): void;
}) {
  const runtimeOverride = useOverride("orchestrator.runtime");
  const jevOverride = useOverride("orchestrator.jev.disabled");
  const floorOverride = useOverride("orchestrator.jev.minConfidence");
  const runtimes = useRuntimes();
  const keyInput = useRef<HTMLInputElement>(null);
  return (
    <SetupPanel
      title="Orchestrator"
      description={
        <>
          The orchestrator reads each task, chooses an agent for every
          &quot;auto&quot; stage, and scores every agent stage for its own work,
          knowing the model each score routes to. Go validates every decision.
        </>
      }
    >
      <Setting label="Runtime" field="orchestrator.runtime">
        <select
          className={inputClass}
          aria-label="Orchestrator runtime"
          value={orchestrator.runtime}
          disabled={Boolean(runtimeOverride)}
          onChange={(event) =>
            update((draft) => {
              draft.orchestrator.runtime = event.target.value as Runtime | "";
            })
          }
        >
          {/* The runtime left out of inkuna.yaml. */}
          <option value="">Automatic (each project&apos;s runtime)</option>
          <RuntimeOptions runtimes={runtimes} value={orchestrator.runtime} />
        </select>
      </Setting>
      <TextSetting
        label="Model override"
        ariaLabel="Orchestrator model"
        field="orchestrator.model"
        value={orchestrator.model}
        placeholder="blank keeps policy routing"
        hint={
          orchestrator.model && !orchestrator.runtime && !runtimeOverride
            ? "Not used until a runtime is chosen: a model belongs to one CLI"
            : undefined
        }
        onChange={(value) =>
          update((draft) => {
            draft.orchestrator.model = value;
          })
        }
      />
      <TextSetting
        label="Reasoning effort"
        ariaLabel="Orchestrator reasoning effort"
        field="orchestrator.reasoningEffort"
        value={orchestrator.reasoningEffort}
        placeholder="low, medium, high, xhigh"
        onChange={(value) =>
          update((draft) => {
            draft.orchestrator.reasoningEffort = value.trim() || undefined;
          })
        }
      />
      <Setting
        label="Max turns"
        field="orchestrator.maxTurns"
        hint="0 leaves the planning call unlimited within its timeout"
      >
        <NumberInput
          aria-label="Orchestrator max turns"
          min={0}
          value={orchestrator.maxTurns ?? 0}
          onCommit={(value) =>
            update((draft) => {
              draft.orchestrator.maxTurns = value || undefined;
            })
          }
        />
      </Setting>
      <CheckRow
        aria-label="Let staffing read the repository"
        checked={orchestrator.readTools ?? false}
        onChange={(event) =>
          update((draft) => {
            draft.orchestrator.readTools = event.target.checked || undefined;
          })
        }
      >
        Let staffing read the repository with read-only tools (otherwise it has
        no tools and works from the request alone)
      </CheckRow>
      <CheckRow
        aria-label="Disable orchestrator"
        checked={orchestrator.disabled ?? false}
        onChange={(event) =>
          update((draft) => {
            draft.orchestrator.disabled = event.target.checked;
          })
        }
      >
        Disable the orchestrator (deterministic staffing only)
      </CheckRow>

      <h3 className="mt-6 mb-0 text-[13px] font-semibold">Jev</h3>
      <p className="mt-1 mb-0 text-xs leading-relaxed text-muted">
        Jev, TypeSafe&apos;s judgment model, staffs the stages it is sure about
        in one call; only the rest go to the orchestrator.
      </p>
      {jev && (
        <JevStatusLine
          status={jev}
          runtimes={runtimes}
          onAddKey={() => keyInput.current?.focus()}
        />
      )}
      <CheckRow
        aria-label="Use Jev when a TypeSafe key is available"
        checked={!orchestrator.jev?.disabled}
        disabled={Boolean(jevOverride)}
        onChange={(event) =>
          update((draft) => {
            // On is the default, so turning Jev back on leaves no key behind.
            const settings: JevSettings = {
              ...draft.orchestrator.jev,
              disabled: true,
            };
            if (event.target.checked) delete settings.disabled;
            setJev(draft, settings);
          })
        }
      >
        Use Jev when a TypeSafe key is available
        {jevOverride && (
          <>
            {" "}
            <Chip tone="warn">
              overridden by ${jevOverride.variable}={jevOverride.value}
            </Chip>
          </>
        )}
      </CheckRow>
      <TextSetting
        label="Jev model"
        field="orchestrator.jev.model"
        value={orchestrator.jev?.model}
        placeholder={jev?.defaultModel ?? "the pinned default"}
        hint="A pinned version, so staffing does not change when TypeSafe releases a model"
        onChange={(value) =>
          update((draft) => {
            setJev(draft, {
              ...draft.orchestrator.jev,
              model: value.trim() || undefined,
            });
          })
        }
      />
      <Setting
        label="Jev confidence floor"
        field="orchestrator.jev.minConfidence"
        hint="Between 0 and 1: a stage Jev is less sure of goes to the orchestrator"
      >
        <DecimalInput
          aria-label="Jev confidence floor"
          value={orchestrator.jev?.minConfidence}
          placeholder={
            jev ? String(jev.defaultMinConfidence) : "the measured default"
          }
          disabled={Boolean(floorOverride)}
          onCommit={(value) =>
            update((draft) => {
              setJev(draft, {
                ...draft.orchestrator.jev,
                minConfidence: value,
              });
            })
          }
        />
      </Setting>
      {onStoreKey && (
        <TypeSafeKeyForm
          inputRef={keyInput}
          status={jev}
          saving={saving}
          onStore={onStoreKey}
          onRemove={onRemoveKey}
        />
      )}
    </SetupPanel>
  );
}

type JevSettings = NonNullable<ConfigFile["orchestrator"]["jev"]>;

/** Sets orchestrator.jev, leaving nothing in inkuna.yaml when it is empty. */
function setJev(draft: ConfigFile, settings: JevSettings) {
  const kept: JevSettings = Object.fromEntries(
    Object.entries(settings).filter(([, value]) => value !== undefined),
  );
  draft.orchestrator.jev = Object.keys(kept).length > 0 ? kept : undefined;
}

const sourceText: Record<string, string> = {
  environment: "the environment",
  keychain: "the keychain",
};

const troubleLabels: Record<string, string> = {
  rejected: "Key rejected",
  unreachable: "Unreachable",
  refused: "Request refused",
  unreadable: "Key unreadable",
};

/** Says whether Jev staffs plans, as Go reports it for the saved settings. */
function JevStatusLine({
  status,
  runtimes,
  onAddKey,
}: {
  status: JevStatus;
  runtimes: RuntimeInfo[];
  onAddKey(): void;
}) {
  const escalation =
    runtimes.find((runtime) => runtime.name === status.escalation)?.label ??
    (status.escalation || "each project's default runtime");
  const source = status.keySource
    ? `Key from ${sourceText[status.keySource] ?? status.keySource}.`
    : "";
  let badge: React.ReactNode;
  let text: React.ReactNode;
  switch (status.state) {
    case "active":
      badge = <Chip tone="green">Active</Chip>;
      text = `Jev staffs first; unsure stages go to ${escalation}. ${source}`;
      break;
    case "off":
      badge = <Chip tone="muted">Off</Chip>;
      text = [status.detail && `${status.detail}.`, source]
        .filter(Boolean)
        .join(" ");
      break;
    case "missing":
      badge = <Chip tone="warn">Not set up</Chip>;
      text = <LinkButton onClick={onAddKey}>add a TypeSafe API key</LinkButton>;
      break;
    default:
      badge = (
        <Chip tone="error">{troubleLabels[status.state] ?? status.state}</Chip>
      );
      text = [
        status.detail,
        status.checkedAt && `(${formatTime(status.checkedAt)})`,
      ]
        .filter(Boolean)
        .join(" ");
  }
  return (
    <p
      aria-label="Jev status"
      className="mt-3 mb-0 flex flex-wrap items-center gap-2 text-xs leading-relaxed text-ink-soft"
    >
      {badge}
      <span className="min-w-0 wrap-anywhere">{text}</span>
    </p>
  );
}

/**
 * Takes TYPESAFE_API_KEY for the keychain. The value leaves the form before
 * the round trip, so it is never rendered again whatever the outcome.
 */
function TypeSafeKeyForm({
  inputRef,
  status,
  saving,
  onStore,
  onRemove,
}: {
  inputRef: React.RefObject<HTMLInputElement | null>;
  status?: JevStatus;
  saving: boolean;
  onStore(value: string): Promise<boolean>;
  onRemove?(): void;
}) {
  const [value, setValue] = useState("");
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    const entered = value;
    setValue("");
    await onStore(entered);
  }
  return (
    <div className="mt-4">
      <form className={formGridClass} onSubmit={(event) => void submit(event)}>
        <input
          ref={inputRef}
          className={inputClass}
          aria-label="TypeSafe API key"
          type="password"
          placeholder={
            status?.keySource
              ? "paste a new key to replace it"
              : "TYPESAFE_API_KEY"
          }
          value={value}
          onChange={(event) => setValue(event.target.value)}
          autoComplete="off"
          spellCheck={false}
        />
        <Button
          type="submit"
          variant="primary"
          disabled={saving || !value.trim()}
        >
          Store key in keychain
        </Button>
      </form>
      <small className="mt-2 block text-[11px] leading-relaxed text-muted">
        Get a key at{" "}
        <LinkButton onClick={() => openExternal(typesafeConsole)}>
          console.typesafe.ai
        </LinkButton>
        . It goes to the keychain, is never shown again, and no worker gets it.
        {status?.keySource === "environment" &&
          " The environment's TYPESAFE_API_KEY wins over the keychain for this launch."}
        {status?.keySource === "keychain" && onRemove && (
          <>
            {" "}
            <LinkButton disabled={saving} onClick={onRemove}>
              Remove key
            </LinkButton>
          </>
        )}
      </small>
    </div>
  );
}

/** What a decimal field's text stands for: undefined when blank. */
function decimalOf(text: string) {
  return text.trim() === "" ? undefined : Number(text);
}

/**
 * A decimal input that keeps what the user typed and reports a number, or
 * undefined once cleared. Go checks the range, and the setting shows why.
 */
function DecimalInput({
  value,
  onCommit,
  ...props
}: {
  value: number | undefined;
  onCommit(value: number | undefined): void;
} & Omit<
  React.InputHTMLAttributes<HTMLInputElement>,
  "value" | "onChange" | "type"
>) {
  const [text, setText] = useState(value === undefined ? "" : String(value));
  // Follow outside changes (load, discard) unless they match what is typed.
  useEffect(() => {
    setText((current) =>
      decimalOf(current) === value ? current : (value?.toString() ?? ""),
    );
  }, [value]);
  const valid = Number.isFinite(decimalOf(text) ?? 0);
  return (
    <input
      {...props}
      type="text"
      inputMode="decimal"
      className={inputClass}
      aria-invalid={!valid}
      value={text}
      onChange={(event) => {
        const next = event.target.value;
        setText(next);
        const parsed = decimalOf(next);
        if (parsed === undefined || Number.isFinite(parsed)) onCommit(parsed);
      }}
      onBlur={() => {
        if (!valid) setText(value?.toString() ?? "");
      }}
    />
  );
}
