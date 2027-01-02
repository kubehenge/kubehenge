import { useState, type JSX } from "react";

import { GateButton } from "./blocked";
import { clusterPath } from "./cluster-paths";
import { Link, navigate } from "./router";
import { ServicesPlan } from "./ServicesPlan";
import { everyService, ServiceTicks, tickQuery } from "./ServiceTicks";
import type { ServicesState, ServiceUser, SharedServices } from "./types";
import { Copy, Status, type Health } from "./ui";

export const states: Record<ServicesState, { state: Health | "idle"; text: string }> = {
  settingUp: { state: "progress", text: "Setting up" },
  ready: { state: "ok", text: "Ready" },
  full: { state: "error", text: "Full" },
  off: { state: "idle", text: "Off" },
  lost: { state: "error", text: "Cluster deleted" },
  deleting: { state: "progress", text: "Deleting" },
};

export function SetUp({ noCreate }: { noCreate: string | undefined }): JSX.Element {
  const [ticks, setTicks] = useState(everyService);
  return (
    <div className="box">
      <p>A services cluster runs shared services for your other clusters.</p>
      <ServiceTicks ticks={ticks} onChange={setTicks} headed />
      <div className="actions">
        <GateButton
          className="primary"
          reason={noCreate}
          onClick={() => navigate(`/clusters/new?services=new&with=${tickQuery(ticks)}`)}
        >
          Set up
        </GateButton>
        {noCreate !== undefined && <span className="action-reason">{noCreate}</span>}
      </div>
    </div>
  );
}

export function UsedBy({ clients }: { clients: ServiceUser[] | undefined }): JSX.Element | null {
  if (clients === undefined || clients.length === 0) {
    return null;
  }
  return (
    <>
      <dt>Clusters</dt>
      <dd>
        {clients.map((c) => (
          <div key={`${c.namespace}/${c.name}`}>
            <Link to={clusterPath(c.namespace, c.name)}>{c.name}</Link>
          </div>
        ))}
      </dd>
    </>
  );
}

function Service({
  title,
  state,
  address,
  sizeGiB,
  clients,
  error,
}: {
  title: string;
  state: { state: Health | "idle"; text: string };
  address?: string | undefined;
  sizeGiB?: number | undefined;
  clients?: ServiceUser[] | undefined;
  error?: string | undefined;
}): JSX.Element {
  const errors = [
    error,
    ...(clients ?? []).map((c) => {
      const said = c.lastError ?? c.message;
      return said === undefined || said === "" ? undefined : `${c.name}: ${said}`;
    }),
  ].filter((e) => e !== undefined && e !== "");
  return (
    <section className="box" aria-label={title}>
      <h3>{title}</h3>
      <dl className="summary">
        <dt>State</dt>
        <dd>
          <Status state={state.state} text={state.text} />
        </dd>
        {address !== undefined && address !== "" && (
          <>
            <dt>Address</dt>
            <dd>
              <code>{address}</code> <Copy text={address} label="Copy" ariaLabel={`Copy ${title} address`} />
            </dd>
          </>
        )}
        {sizeGiB !== undefined && (
          <>
            <dt>Disk size</dt>
            <dd>{sizeGiB} GiB</dd>
          </>
        )}
        <UsedBy clients={clients} />
        {errors.length > 0 && (
          <>
            <dt>Last error</dt>
            <dd>{errors.join(". ")}</dd>
          </>
        )}
      </dl>
    </section>
  );
}

// A connected cluster's message says how it is connected and is no error.
const failing = (clients: (ServiceUser & { connected?: boolean })[]): ServiceUser[] =>
  clients.map(({ connected, message, ...c }) => (connected === true || message === undefined ? c : { ...c, message }));

export function Others({ services: s }: { services: SharedServices }): JSX.Element {
  const { backups, metrics, logs, argocd, scanning } = s;
  return (
    <>
      {backups?.enabled === true && (
        <Service
          title="Backups"
          state={states[backups.state ?? "settingUp"]}
          address={backups.address}
          sizeGiB={backups.sizeGiB}
          clients={backups.clients}
          error={backups.message}
        />
      )}
      {metrics !== undefined && (
        <Service
          title="Metrics"
          state={states[metrics.state]}
          address={metrics.address}
          sizeGiB={metrics.sizeGiB}
          clients={failing(metrics.clients)}
        />
      )}
      {logs !== undefined && (
        <Service
          title="Logs"
          state={states[logs.state]}
          address={logs.address}
          sizeGiB={logs.sizeGiB}
          clients={failing(logs.clients)}
        />
      )}
      {scanning !== undefined && <Service title="Scanning" state={states[scanning]} clients={undefined} />}
      {argocd !== undefined && (
        <Service title="Argo CD" state={argocd.offered ? states.ready : states.off} clients={argocd.clients} />
      )}
      <ServicesPlan />
    </>
  );
}
