import type { JSX } from "react";

import { serviceNames, type ServiceName } from "./services-plan-api";

export type Ticks = Record<ServiceName, boolean>;

const order = Object.keys(serviceNames) as ServiceName[];

export const everyService: Ticks = { registry: true, backups: true, metrics: true, logs: true, argocd: true };

export const tickQuery = (ticks: Ticks): string => order.filter((s) => ticks[s]).join(",");

export const ticksFrom = (query: string): Ticks => {
  const asked = new Set(query.split(","));
  return Object.fromEntries(order.map((s) => [s, asked.has(s)])) as Ticks;
};

export const tickedNames = (ticks: Ticks): string[] => order.filter((s) => ticks[s]).map((s) => serviceNames[s]);

export function ServiceTicks({ ticks, onChange }: { ticks: Ticks; onChange: (next: Ticks) => void }): JSX.Element {
  return (
    <fieldset className="choices">
      <legend>Services</legend>
      {order.map((service) => (
        <label key={service} className="check">
          <input
            type="checkbox"
            checked={ticks[service]}
            onChange={(e) => onChange({ ...ticks, [service]: e.target.checked })}
          />{" "}
          {serviceNames[service]}
        </label>
      ))}
    </fieldset>
  );
}
