import { Fragment, type JSX, type ReactNode } from "react";

import { managementEditPath } from "./admin-views";
import { blockOf, GateButton, Reason } from "./blocked";
import { navigate } from "./router";
import type { SetupStatus } from "./types";

export function SettingsFacts({
  status,
  title,
  rows,
  section,
}: {
  status: SetupStatus;
  title: string;
  rows: [string, ReactNode][];
  section: string;
}): JSX.Element | null {
  const block = blockOf(status.blocked, "apply");
  if (rows.length === 0) {
    return null;
  }
  return (
    <div className="box">
      <h3>{title}</h3>
      <div className="summary-head">
        <dl className="summary">
          {rows.map(([name, value]) => (
            <Fragment key={name}>
              <dt>{name}</dt>
              <dd>{value}</dd>
            </Fragment>
          ))}
        </dl>
        <div className="actions">
          <GateButton
            reason={block?.why}
            ariaLabel={`Change ${title}`}
            onClick={() => navigate(`${managementEditPath}#${section}`)}
          >
            Change
          </GateButton>
          <Reason block={block} />
        </div>
      </div>
    </div>
  );
}

export function CertificateCheck({ status }: { status: SetupStatus }): JSX.Element {
  const off = status.proxmoxInsecure === true;
  return (
    <div className="box">
      <h3>Connection</h3>
      <dl className="summary">
        <dt>Certificate check</dt>
        <dd>{off ? "Off" : "On"}</dd>
      </dl>
      {off && (
        <>
          <p>To switch it on, run this on the Proxmox VE node, then apply the management cluster again.</p>
          <p>
            <code>sh install.sh --upgrade --proxmox-ca &lt;file&gt;</code>
          </p>
        </>
      )}
    </div>
  );
}
