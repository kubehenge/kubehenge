import { useState, type JSX, type ReactNode } from "react";

export function WizardGroup({ title, id, children }: { title: string; id?: string; children: ReactNode }): JSX.Element {
  return (
    <section className="wizard-group" id={id} aria-label={title}>
      <h4>{title}</h4>
      {children}
    </section>
  );
}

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
