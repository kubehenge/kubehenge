import { useEffect, useId, useState, type JSX, type ReactNode, type RefObject } from "react";

import { keyWaitText } from "./create-form";
import { Info } from "./ui";

/** How a step shows in the step bar. */
export type StepState = "current" | "done" | "error" | "waits" | "todo";

const stepTitle: Record<StepState, string> = {
  current: "Current step",
  done: "Done",
  error: "Needs a fix",
  waits: keyWaitText,
  todo: "Not done yet",
};

/** StepBar is the numbered row of steps. The number or mark is drawn by the style, so a button's name stays its step's. */
export function StepBar({
  steps,
  states,
  locked,
  navRef,
  onGo,
}: {
  steps: readonly string[];
  states: readonly StepState[];
  /** Whether a step is out of reach until the ones before it are right. */
  locked: readonly boolean[];
  navRef: RefObject<HTMLElement | null>;
  onGo: (index: number) => void;
}): JSX.Element {
  return (
    <nav ref={navRef} className="wizard-steps" aria-label="Steps">
      {steps.map((s, i) => {
        const state = states[i] ?? "todo";
        return (
          <button
            key={s}
            type="button"
            className={state === "current" ? "tab active" : "tab"}
            data-state={state}
            aria-current={state === "current" ? "step" : undefined}
            title={stepTitle[state]}
            disabled={locked[i]}
            onClick={() => onGo(i)}
          >
            {s}
          </button>
        );
      })}
    </nav>
  );
}

/**
 * SectionNav lists the sections of a form that shows them all at once and follows the scroll. A section
 * with a problem is marked.
 */
export function SectionNav({
  sections,
}: {
  sections: readonly { id: string; label: string; bad: boolean }[];
}): JSX.Element {
  const [active, setActive] = useState(sections[0]?.id);
  const ids = sections.map((s) => s.id).join(" ");
  useEffect(() => {
    const inView = new Set<string>();
    const seen = new IntersectionObserver(
      (entries) => {
        for (const e of entries) {
          if (e.isIntersecting) {
            inView.add(e.target.id);
          } else {
            inView.delete(e.target.id);
          }
        }
        const first = ids.split(" ").find((id) => inView.has(id));
        if (first !== undefined) {
          setActive(first);
        }
      },
      { rootMargin: "-90px 0px -60% 0px" },
    );
    for (const id of ids.split(" ")) {
      const el = document.querySelector(`#${CSS.escape(id)}`);
      if (el !== null) {
        seen.observe(el);
      }
    }
    return () => seen.disconnect();
  }, [ids]);
  return (
    <nav className="section-nav" aria-label="Sections">
      {sections.map((s) => (
        <button
          key={s.id}
          type="button"
          className={s.id === active ? "section-link active" : "section-link"}
          data-state={s.bad ? "error" : undefined}
          aria-current={s.id === active ? "location" : undefined}
          onClick={() => {
            setActive(s.id);
            document.querySelector(`#${CSS.escape(s.id)}`)?.scrollIntoView({ block: "start" });
          }}
        >
          {s.label}
        </button>
      ))}
    </nav>
  );
}

/**
 * SetupAdvanced holds the fields of a step that hardly anyone changes, closed while the defaults
 * hold. It opens by itself on a problem and stays open once opened.
 */
export function SetupAdvanced({
  title = "Advanced",
  note,
  open,
  onOpen,
  children,
}: {
  title?: string;
  /** What is set inside, shown beside the heading while it is closed. */
  note?: string | undefined;
  /** Whether a problem or a value inside asks for it to be open. */
  open: boolean;
  onOpen?: (open: boolean) => void;
  children: ReactNode;
}): JSX.Element {
  const [opened, setOpened] = useState(false);
  return (
    <details
      className="wizard-group advanced-group"
      open={opened || open}
      onToggle={(e) => {
        setOpened(e.currentTarget.open);
        onOpen?.(e.currentTarget.open);
      }}
    >
      <summary>
        <h4>{title}</h4>
        {note !== undefined && note !== "" && <span className="group-value">{note}</span>}
      </summary>
      {children}
    </details>
  );
}

/**
 * SwitchRow is one yes or no: its switch, an "i" for the rare explanation and a short hint under it.
 * Children are settings that only apply while it is on.
 */
export function SwitchRow({
  checked,
  onChange,
  label,
  about,
  info,
  hint,
  disabled,
  children,
}: {
  checked: boolean;
  onChange: (on: boolean) => void;
  label: string;
  about?: string;
  info?: ReactNode;
  hint?: string;
  disabled?: boolean;
  children?: ReactNode;
}): JSX.Element {
  const hintId = useId();
  return (
    <div className="switch-row">
      <label className="check">
        <input
          type="checkbox"
          checked={checked}
          disabled={disabled}
          aria-describedby={hint === undefined ? undefined : hintId}
          onChange={(e) => onChange(e.target.checked)}
        />{" "}
        {label}
      </label>
      {info !== undefined && <Info about={about ?? label}>{info}</Info>}
      {hint !== undefined && (
        <p className="hint" id={hintId}>
          {hint}
        </p>
      )}
      {children}
    </div>
  );
}
