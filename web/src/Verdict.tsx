import type { JSX } from "react";

import { standing } from "./fleet";
import { ReportClusterProblem } from "./ReportProblem";
import type { Cluster, ClusterHealth } from "./types";
import { dateTime, timeOnly, Detail, filled, Status } from "./ui";

// Verdict is the cluster's verdict as its badge gives it, from this read, and behind it why nothing
// from inside the cluster shows when nothing does.
export function Verdict({
  cluster: c,
  health: h,
  stale,
}: {
  cluster: Cluster;
  health: ClusterHealth;
  stale: boolean;
}): JSX.Element {
  const at = timeOnly(h.read);
  const s = standing(c, { ...h, namespace: c.namespace, name: c.name });
  return (
    <div className="verdict">
      <Status state={s.state} text={s.verdict} />
      {filled(h.workload) && <Detail>{h.workload}</Detail>}
      <span className="spacer" />
      <ReportClusterProblem cluster={c} health={h} />
      {stale && (
        <span className="hint-warning" title={dateTime(h.read)}>
          {`Stale, read at ${at}`}
        </span>
      )}
    </div>
  );
}
