import type { JSX } from "react";

import { api } from "./api";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { InterfaceCertificate } from "./InterfaceCertificate";
import { ExportBox } from "./ManagementRecovery";
import type { SetupStatus } from "./types";
import { ReadError, pollIdle, usePoll } from "./ui";

// ApplianceExport is the appliance's own backup: its state, saved in one file.
function ApplianceExport(): JSX.Element | null {
  const read = usePoll(api.managementBackups, pollIdle);
  if (read.data?.settings === undefined) {
    return read.error === undefined ? null : <ReadError read={read} />;
  }
  return <ExportBox backups={read.data} />;
}

/** AppliancePage is Administration's page of the appliance itself: its release, its address and certificate, its export. */
export function AppliancePage({ status, onChanged }: { status: SetupStatus; onChanged: () => void }): JSX.Element {
  return (
    <>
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
      <section className="panel">
        <InterfaceCertificate onChanged={onChanged} />
      </section>
    </>
  );
}
