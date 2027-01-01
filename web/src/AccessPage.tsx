import type { JSX } from "react";

import { rightsDocs, signInDocs } from "./docs";
import type { SetupStatus } from "./types";
import { Copy } from "./ui";

const minuteSeconds = 60;
const hourSeconds = 3600;
const daySeconds = 86_400;

const span = (seconds: number): string => {
  let [size, unit] = [minuteSeconds, "minute"];
  if (seconds % daySeconds === 0) {
    [size, unit] = [daySeconds, "day"];
  } else if (seconds % hourSeconds === 0) {
    [size, unit] = [hourSeconds, "hour"];
  }
  const count = Math.round(seconds / size);
  return `${count} ${count === 1 ? unit : `${unit}s`}`;
};

export function SignInTimes({ status }: { status: SetupStatus }): JSX.Element | null {
  const { sessionIdleSeconds: idle, sessionMaxSeconds: max } = status;
  if (max === undefined) {
    return null;
  }
  return (
    <div className="box">
      <h3>Sign-in</h3>
      <div className="summary-head">
        <p>{`Ends after ${idle === undefined ? "" : `${span(idle)} unused or `}${span(max)} in all.`}</p>
        <div className="actions">
          <a className="button" href={signInDocs} target="_blank" rel="noreferrer">
            Change
          </a>
        </div>
      </div>
    </div>
  );
}

const jobs = [
  {
    job: "See clusters",
    right: "VM.Audit on the pool kubehenge",
    command: "pveum acl modify /pool/kubehenge --groups <group> --roles PVEAuditor",
  },
  {
    job: "Create and change clusters",
    right: "VM.Allocate, Datastore.AllocateSpace, SDN.Use",
    command: [
      "pveum acl modify /pool/kubehenge --groups <group> --roles PVEVMAdmin,PVEPoolUser",
      "pveum acl modify /storage/<storage> --groups <group> --roles PVEDatastoreUser",
      "pveum acl modify /sdn/zones/<zone>/<bridge> --groups <group> --roles PVESDNUser",
    ].join("\n"),
  },
  {
    job: "Download a kubeconfig",
    right: "Sys.Modify on the cluster's pool",
    command: [
      'pveum role add KubehengeClusterAdmin --privs "VM.Audit VM.Allocate Sys.Modify Pool.Audit"',
      "pveum acl modify /pool/kubehenge/clusters.<cluster> --groups <group> --roles KubehengeClusterAdmin",
    ].join("\n"),
  },
  {
    job: "Use Administration",
    right: "Administrator role on /",
    command: "pveum acl modify / --groups <group> --roles Administrator",
  },
] as const;

export function AccessRights(): JSX.Element {
  return (
    <div className="box">
      <h3>Proxmox VE rights</h3>
      {jobs.map(({ job, right, command }) => (
        <div key={job} className="right">
          <h4>{job}</h4>
          <p className="muted">{right}</p>
          <code className="command">{command}</code>
          <Copy text={command} label="Copy command" ariaLabel={`Copy command: ${job}`} />
        </div>
      ))}
      <p>
        <a href={rightsDocs} target="_blank" rel="noreferrer">
          All rights
        </a>
      </p>
    </div>
  );
}
