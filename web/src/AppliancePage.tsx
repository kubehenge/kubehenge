import type { JSX } from "react";

import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { Credentials } from "./Credentials";
import { RequirePassphrase } from "./StatePassphrase";
import type { SetupStatus } from "./types";

/** AppliancePage is Administration's page of the appliance itself: its release first, then access. */
export function AppliancePage({
  status,
  running,
  onChanged,
}: {
  status: SetupStatus;
  running: boolean;
  onChanged: () => void;
}): JSX.Element {
  return (
    <>
      <section className="panel appliance-grid">
        <ApplianceUpgrades />
      </section>
      <section className="panel columns">
        <RequirePassphrase status={status} onChanged={onChanged} />
        <Credentials running={running} />
      </section>
      {status.proxmoxInsecure === true && (
        <section className="panel">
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
        </section>
      )}
    </>
  );
}
