import { useEffect, type JSX } from "react";

import { adminPath, adminViews, type AdminView } from "./admin-views";
import { AdminPage } from "./AdminPages";
import { api } from "./api";
import { anyBlocked } from "./blocked";
import { ManagementBehind } from "./ManagementUpgrade";
import { Link } from "./router";
import type { Job } from "./types";
import { Skeleton, Status, pollIdle, pollRunning, usePoll, Views, ReadError } from "./ui";

// What a run of the management cluster does, other than applying it.
const runningWhat: Partial<Record<NonNullable<Job["kind"]>, string>> = {
  remove: "Removing the management cluster",
  "etcd-restore": "Restoring the management cluster's etcd",
};

function AdminHead({ view }: { view: AdminView }): JSX.Element {
  return (
    <>
      <div className="page-head">
        <div className="page-title">
          <h2>Administration</h2>
        </div>
      </div>
      <Views label="Administration pages" open={view}>
        {adminViews.map((v) => (
          <Link key={v.path} to={adminPath(v.path)} current={view === v.path}>
            {v.label}
          </Link>
        ))}
      </Views>
    </>
  );
}

// Administration is the appliance's own pages for those who may set it up: the management cluster's
// settings and removal, Kubehenge's upgrades and repair access, the management cluster's etcd
// backups, VM templates, the interface's certificate and the DNS-01 credential for every cluster. One poll of the setup status
// serves them all, so they agree on whether a run is going on.
export function Administration({ view, onSetupChanged }: { view: AdminView; onSetupChanged: () => void }): JSX.Element {
  const read = usePoll(api.setupStatus, (s) =>
    s?.job?.state === "running" || anyBlocked(s?.blocked) ? pollRunning : pollIdle,
  );
  const { data: status, error, reload } = read;
  // Once a removal is over there is nothing left to administer here: the setup takes over.
  const gone =
    status !== undefined && !status.ready && status.job?.kind === "remove" && status.job.state === "succeeded";
  useEffect(() => {
    if (gone) {
      onSetupChanged();
    }
  }, [gone, onSetupChanged]);

  if (!status) {
    return (
      <section className="page">
        <AdminHead view={view} />
        <section className="panel">
          <ReadError read={read} />
          {error === undefined && <Skeleton rows={6} />}
        </section>
      </section>
    );
  }
  const running = status.job?.state === "running";
  return (
    <section className="page">
      <AdminHead view={view} />
      <ReadError read={read} />
      <ManagementBehind
        status={status}
        onStarted={() => {
          void reload();
        }}
      />
      {running && view !== "management" && (
        <output className="notice">
          <Status
            state="progress"
            text={runningWhat[status.job?.kind ?? "apply"] ?? "Applying the management cluster"}
          />{" "}
          <Link to={adminPath("management")}>View progress</Link>
        </output>
      )}
      <div className="object-view">
        <AdminPage view={view} status={status} running={running} reload={reload} onSetupChanged={onSetupChanged} />
      </div>
    </section>
  );
}
