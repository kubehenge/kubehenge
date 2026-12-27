import type { JSX } from "react";

import { standing, useFleet } from "./fleet";
import { ReportClusterProblem } from "./ReportProblem";
import { RestoreSecrets } from "./RestoreSecrets";
import type { Cluster, ClusterHealth } from "./types";
import { dateTime, timeOnly, Detail, filled, Status } from "./ui";

/** useUpgradeTold tells whether the cluster upgrades and the line of a run above the page says so. */
export function useUpgradeTold(c: Cluster): boolean {
  const listed = useFleet()?.runs?.some(
    (r) => r.state !== "succeeded" && r.namespace === c.namespace && r.cluster === c.name,
  );
  return listed === true && standing(c).verdict === "Upgrading";
}

// Verdict is the cluster's verdict as its badge gives it, from this read, and behind it why nothing
// from inside the cluster shows when nothing does.
export function Verdict({
  cluster: c,
  health: h,
  stale,
  told,
}: {
  cluster: Cluster;
  health: ClusterHealth;
  stale: boolean;
  /** Whether the page says the verdict already. */
  told: boolean;
}): JSX.Element {
  const at = timeOnly(h.read);
  const s = standing(c, { ...h, namespace: c.namespace, name: c.name });
  return (
    <>
      <div className="verdict">
        {!told && <Status state={s.state} text={s.verdict} />}
        {filled(h.workload) && <Detail>{h.workload}</Detail>}
        <span className="spacer" />
        <ReportClusterProblem cluster={c} health={h} />
        {stale && (
          <span className="hint-warning" title={dateTime(h.read)}>
            {`Stale, read at ${at}`}
          </span>
        )}
      </div>
      <RestoreSecrets cluster={{ namespace: c.namespace, name: c.name }} conditions={h.clusterConditions} />
    </>
  );
}
