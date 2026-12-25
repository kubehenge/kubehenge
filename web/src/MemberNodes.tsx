import { useId, type JSX, type ReactNode } from "react";

import type { ManagementMember } from "./types";

export function MemberNodes({
  members,
  chosen,
  options,
  onChange,
  children,
}: {
  members: ManagementMember[];
  chosen: string[];
  options: { node: string; label: string; online: boolean }[];
  onChange: (nodes: string[]) => void;
  children: ReactNode;
}): JSX.Element {
  const ids = useId();
  const nodeOf = (i: number): string => chosen[i % Math.max(chosen.length, 1)] ?? "";
  const choose = (i: number, node: string): void => {
    onChange(members.map((_, j) => (j === i ? node : nodeOf(j))));
  };
  return (
    <fieldset className="group node-row member-nodes">
      <legend>Proxmox VE nodes</legend>
      {members.map((m, i) => {
        const current = nodeOf(i);
        const gone = m.removed === true && m.node === current;
        return (
          <div key={m.name} className="check">
            <label htmlFor={`${ids}-${m.name}`}>{m.name}</label>{" "}
            <select id={`${ids}-${m.name}`} value={current} onChange={(e) => choose(i, e.target.value)}>
              {gone && <option value={current}>{current} (removed)</option>}
              {options
                .filter((o) => o.online || o.node === current)
                .map((o) => (
                  <option key={o.node} value={o.node}>
                    {o.label}
                  </option>
                ))}
            </select>
          </div>
        );
      })}
      {children}
    </fieldset>
  );
}
