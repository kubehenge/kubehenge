import type { JSX } from "react";

import { serviceNames, serviceOrder, type ServiceName } from "./services-plan-api";

export type Ticks = Record<ServiceName, boolean>;

export const everyService: Ticks = {
  registry: true,
  backups: true,
  metrics: true,
  logs: true,
  argocd: true,
  scanning: true,
};

export const tickQuery = (ticks: Ticks): string => serviceOrder.filter((s) => ticks[s]).join(",");

export const ticksFrom = (query: string): Ticks => {
  const asked = new Set(query.split(","));
  return {
    registry: asked.has("registry"),
    backups: asked.has("backups"),
    metrics: asked.has("metrics"),
    logs: asked.has("logs"),
    argocd: asked.has("argocd"),
    scanning: asked.has("scanning"),
  };
};

export const tickedNames = (ticks: Ticks): string[] => serviceOrder.filter((s) => ticks[s]).map((s) => serviceNames[s]);

export function ServiceTicks({
  ticks,
  onChange,
  headed = false,
}: {
  ticks: Ticks;
  onChange: (next: Ticks) => void;
  headed?: boolean;
}): JSX.Element {
  return (
    <fieldset className="group">
      <legend className={headed ? "visually-hidden" : undefined}>Services</legend>
      {serviceOrder.map((service) => (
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
