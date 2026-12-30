import type { JSX } from "react";

import { api } from "./api";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { signInDocs } from "./docs";
import { ExportBox, SnapshotKey } from "./ManagementRecovery";
import type { SetupStatus } from "./types";
import { ReadError, pollIdle, usePoll } from "./ui";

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

function SignInTimes({ idle, max }: { idle: number | undefined; max: number }): JSX.Element {
  return (
    <div className="box">
      <h3>Sign-in</h3>
      <p>
        {`Ends after ${idle === undefined ? "" : `${span(idle)} unused or `}${span(max)} in all. `}
        <a href={signInDocs} target="_blank" rel="noreferrer">
          Change
        </a>
      </p>
    </div>
  );
}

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
      {status.sessionMaxSeconds !== undefined && (
        <SignInTimes idle={status.sessionIdleSeconds} max={status.sessionMaxSeconds} />
      )}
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
