import type { JSX } from "react";

import { managementEditPath } from "./admin-views";
import { targetSummary } from "./BackupTargets";
import { Link } from "./router";
import type { BackupTarget } from "./types";

/** The backup targets are part of the management cluster's settings, so they change with an apply there. */
export const targetsPath = `${managementEditPath}#backup-targets`;

// TargetList shows the targets the settings hold, beside the backups that go to one of them.
export function TargetList({ targets }: { targets: BackupTarget[] }): JSX.Element {
  return (
    <div className="box">
      <h3>Backup targets</h3>
      {targets.map((t) => (
        <p key={t.name}>{targetSummary(t)}</p>
      ))}
      <div className="actions">
        <Link to={targetsPath}>Edit targets</Link>
      </div>
    </div>
  );
}
