import type { JSX } from "react";

import { api } from "./api";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { ExportBox, SnapshotKey } from "./ManagementRecovery";
import type { SetupStatus } from "./types";
import { ReadError, pollIdle, usePoll } from "./ui";

// ApplianceExport is the appliance's own backup: its state, saved in one file.
function ApplianceExport(): JSX.Element | null {
  const read = usePoll(api.managementBackups, pollIdle);
  if (read.data?.settings === undefined && read.data?.volume === undefined) {
    return read.error === undefined ? null : <ReadError read={read} />;
  }
  return (
    <>
      <ExportBox
        backups={read.data}
        onChanged={() => {
          void read.reload();
        }}
      />
      {read.data.snapshotKey === true && (
        <div className="box">
          <SnapshotKey />
        </div>
      )}
    </>
  );
}

/** AppliancePage is Administration's page of the appliance itself: its release and its export. */
export function AppliancePage({ status }: { status: SetupStatus }): JSX.Element {
  return (
    <section className="panel appliance-grid">
      <ApplianceUpgrades />
      <ApplianceExport />
      {status.proxmoxInsecure === true && (
        <div className="box">
          <h3>Proxmox VE API</h3>
          <dl className="summary">
            <dt>Certificate check</dt>
            <dd>Off</dd>
          </dl>
          <p>To switch it on, run this on the Proxmox VE node, then apply the management cluster again.</p>
          <p>
            <code>sh install.sh --upgrade --proxmox-ca &lt;file&gt;</code>
          </p>
        </div>
      )}
    </section>
  );
}
