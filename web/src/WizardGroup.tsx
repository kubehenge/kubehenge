import { useState, type JSX, type ReactNode } from "react";

/** WizardGroup is a headed section of a step. */
export function WizardGroup({
  title,
  id,
  children,
}: {
  title: string;
  /** The anchor a link from another page lands on. */
  id?: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <section className="wizard-group" id={id} aria-label={title}>
      <h4>{title}</h4>
      {children}
    </section>
  );
}

/**
 * AdvancedGroup holds the fields of a step that few clusters change. It stays closed while the
 * defaults hold and opens by itself on a problem, and its heading says what is set inside it.
 */
export function AdvancedGroup({
  note,
  problem = false,
  children,
}: {
  note?: string | undefined;
  problem?: boolean;
  children: ReactNode;
}): JSX.Element {
  const [opened, setOpened] = useState(false);
  return (
    <details
      className="wizard-group advanced-group"
      open={opened || problem ? true : undefined}
      onToggle={(e) => setOpened(e.currentTarget.open)}
    >
      <summary>
        <h4>Advanced</h4>
        {note !== undefined && <span className="group-value">{note}</span>}
      </summary>
      {children}
    </details>
  );
}
