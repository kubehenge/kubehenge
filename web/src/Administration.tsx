import { useEffect, useId, type JSX } from "react";

import { adminGroups, adminPath, adminViews, type AdminView } from "./admin-views";
import { AdminPage } from "./AdminPages";
import { api } from "./api";
import { anyBlocked } from "./blocked";
import { useManagementVerdict } from "./ManagementHealth";
import { Link, navigate } from "./router";
import type { Job, Upgrades } from "./types";
import { Skeleton, Status, pollIdle, pollRunning, usePoll, ReadError } from "./ui";

const runningWhat: Partial<Record<NonNullable<Job["kind"]>, string>> = {
  remove: "Removing the management cluster",
  "etcd-restore": "Restoring the management cluster's etcd",
};

interface ListProps {
  view: AdminView | "";
  appliance: boolean;
  running: boolean;
  upgrades: Upgrades | undefined;
}

function AdminList({ list }: { list: ListProps }): JSX.Element {
  const { view, appliance, running, upgrades } = list;
  const ids = useId();
  const verdict = useManagementVerdict(undefined);
  const marks: Partial<Record<AdminView, ReturnType<typeof useManagementVerdict>>> = {
    management: running ? { state: "progress", text: "Applying" } : verdict,
    updates: (upgrades?.available.length ?? 0) > 0 ? { state: "warning", text: "Update" } : undefined,
  };
  const shown = adminViews.filter((v) => v.path !== "updates" || appliance);
  const groups = adminGroups.map((group) => ({ group, views: shown.filter((v) => v.group === group) }));
  return (
    <>
      <nav className="admin-list" aria-label="Administration pages">
        {groups.map(({ group, views }) => (
          <div key={group}>
            <span className="admin-group" id={`${ids}${group}`}>
              {group}
            </span>
            <ul aria-labelledby={`${ids}${group}`}>
              {views.map((v) => {
                const mark = marks[v.path];
                return (
                  <li key={v.path}>
                    <Link to={adminPath(v.path)} current={view === v.path}>
                      {v.label}
                      {mark !== undefined && (
                        <>
                          {" "}
                          <Status state={mark.state} text={mark.text} />
                        </>
                      )}
                    </Link>
                  </li>
                );
              })}
            </ul>
          </div>
        ))}
      </nav>
      <select
        className="admin-pick"
        aria-label="Administration page"
        value={view}
        onChange={(e) => {
          const chosen = shown.find((v) => v.path === e.target.value);
          if (chosen !== undefined) {
            navigate(adminPath(chosen.path));
          }
        }}
      >
        {groups.map(({ group, views }) => (
          <optgroup key={group} label={group}>
            {views.map((v) => (
              <option key={v.path} value={v.path}>
                {marks[v.path] === undefined ? v.label : `${v.label} (${marks[v.path]?.text})`}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
    </>
  );
}

function AdminFrame({ list, children }: { list: ListProps; children: JSX.Element }): JSX.Element {
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Administration</h2>
        </div>
      </div>
      <div className="admin-layout">
        <AdminList list={list} />
        <div className="admin-main">{children}</div>
      </div>
    </section>
  );
}

const providersHash = "#identity-providers";

function movedTo(view: AdminView | "", appliance: boolean): AdminView | undefined {
  if (view === "" || (view === "updates" && !appliance)) {
    return appliance ? "updates" : "management";
  }
  return view === "management" && window.location.hash === providersHash ? "access" : undefined;
}

export function Administration({
  view,
  editing = false,
  onSetupChanged,
}: {
  view: AdminView | "";
  editing?: boolean;
  onSetupChanged: () => void;
}): JSX.Element {
  const read = usePoll(api.setupStatus, (s) =>
    s?.job?.state === "running" || anyBlocked(s?.blocked) ? pollRunning : pollIdle,
  );
  const { data: status, error, reload } = read;
  const gone =
    status !== undefined && !status.ready && status.job?.kind === "remove" && status.job.state === "succeeded";
  useEffect(() => {
    if (gone) {
      onSetupChanged();
    }
  }, [gone, onSetupChanged]);

  const upgrades = usePoll(api.upgrades, () => pollIdle);
  const appliance = upgrades.data?.appliance !== false;
  const moved = movedTo(view, appliance);
  useEffect(() => {
    if (moved !== undefined) {
      navigate(`${adminPath(moved)}${window.location.search}${window.location.hash}`, true);
    }
  }, [moved]);

  const running = status?.job?.state === "running";
  const list = { view, appliance, running, upgrades: upgrades.data };
  if (!status || view === "") {
    return (
      <AdminFrame list={list}>
        <section className="panel">
          <ReadError read={read} />
          {error === undefined && <Skeleton rows={6} />}
        </section>
      </AdminFrame>
    );
  }
  return (
    <AdminFrame list={list}>
      <>
        <ReadError read={read} />
        {running && view !== "management" && (
          <output className="notice">
            <Status
              state="progress"
              text={runningWhat[status.job?.kind ?? "apply"] ?? "Applying the management cluster"}
            />{" "}
            <Link to={adminPath("management")}>View progress</Link>
          </output>
        )}
        <div className="object-view admin-view">
          <AdminPage
            view={view}
            editing={editing}
            status={status}
            running={running}
            reload={reload}
            onSetupChanged={onSetupChanged}
          />
        </div>
      </>
    </AdminFrame>
  );
}
