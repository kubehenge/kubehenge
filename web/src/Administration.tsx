import { useEffect, useId, type JSX } from "react";

import { adminGroups, adminName, adminPath, adminViews, type AdminView } from "./admin-views";
import { AdminPage } from "./AdminPages";
import { api } from "./api";
import { anyBlocked } from "./blocked";
import { useManagementVerdict } from "./ManagementHealth";
import { PlanScope } from "./ManagementPlan";
import { changes, settingHome } from "./plan";
import { usePlanStore } from "./plan-store";
import { Link, navigate } from "./router";
import { formOf } from "./setup-form";
import type { Job, SetupStatus, Upgrades } from "./types";
import { Skeleton, Status, pollIdle, pollRunning, usePoll, ReadError } from "./ui";

const runningWhat: Partial<Record<NonNullable<Job["kind"]>, string>> = {
  remove: "Removing the management cluster",
  "etcd-restore": "Restoring the management cluster's etcd",
};

interface ListProps {
  view: AdminView | "";
  running: boolean;
  upgrades: Upgrades | undefined;
  status: SetupStatus | undefined;
}

function AdminList({ list }: { list: ListProps }): JSX.Element {
  const { view, running, upgrades, status } = list;
  const ids = useId();
  const verdict = useManagementVerdict(undefined);
  const newest = upgrades?.available.at(-1);
  const plugins = usePoll(api.plugins, () => pollIdle).data?.plugins;
  const { typed } = usePlanStore();
  const saved = status?.settings;
  const changed =
    saved === undefined
      ? []
      : changes(saved, { ...formOf(saved, status?.etcdRestoreLeftOff), ...typed }, status?.etcdRestoreLeftOff).map(
          (c) => settingHome[c.key],
        );
  const marks: Partial<Record<AdminView, ReturnType<typeof useManagementVerdict>>> = {
    ...Object.fromEntries(changed.map((v) => [v, { state: "changed", text: "Changed" }])),
    ...(running || !changed.includes("management")
      ? { management: running ? { state: "progress", text: "Applying" } : verdict }
      : {}),
    updates: newest === undefined ? undefined : { state: "warning", text: newest },
    plugins: plugins?.some((p) => p.tone === "error") === true ? { state: "error", text: "Stopped" } : undefined,
  };
  const groups = adminGroups.map((group) => ({ group, views: adminViews.filter((v) => v.group === group) }));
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
          const chosen = adminViews.find((v) => v.path === e.target.value);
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

function AdminFrame({ list, name, children }: { list: ListProps; name: string; children: JSX.Element }): JSX.Element {
  return (
    <section className="page">
      <div className="admin-layout">
        <AdminList list={list} />
        <div className="admin-main">
          <div className="page-head">
            <div className="page-title">
              <h2>{name}</h2>
            </div>
          </div>
          {children}
        </div>
      </div>
    </section>
  );
}

const providersHash = "#identity-providers";

function movedTo(view: AdminView | ""): AdminView | undefined {
  if (view === "") {
    return "updates";
  }
  return view === "management" && window.location.hash === providersHash ? "access" : undefined;
}

export function Administration({
  view,
  onSetupChanged,
}: {
  view: AdminView | "";
  onSetupChanged: () => void;
}): JSX.Element {
  const read = usePoll(api.setupStatus, (s) =>
    s?.job?.state === "running" || anyBlocked(s?.blocked) ? pollRunning : pollIdle,
  );
  const { data: status, error, reload } = read;
  const gone =
    status !== undefined &&
    (!status.allowed || (!status.ready && status.job?.kind === "remove" && status.job.state === "succeeded"));
  useEffect(() => {
    if (gone) {
      onSetupChanged();
    }
  }, [gone, onSetupChanged]);

  const upgrades = usePoll(api.upgrades, () => pollIdle);
  const moved = movedTo(view);
  useEffect(() => {
    if (moved !== undefined) {
      navigate(`${adminPath(moved)}${window.location.search}${window.location.hash}`, true);
    }
  }, [moved]);

  const running = status?.job?.state === "running";
  const list = { view, running, upgrades: upgrades.data, status };
  const name = adminName(view);
  if (!status || view === "") {
    return (
      <AdminFrame list={list} name={name}>
        <section className="panel">
          <ReadError read={read} />
          {error === undefined && <Skeleton rows={6} />}
        </section>
      </AdminFrame>
    );
  }
  return (
    <AdminFrame list={list} name={name}>
      <PlanScope status={status} reload={reload}>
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
          <div key={view} className="object-view admin-view">
            <AdminPage view={view} status={status} running={running} reload={reload} onSetupChanged={onSetupChanged} />
          </div>
        </>
      </PlanScope>
    </AdminFrame>
  );
}
