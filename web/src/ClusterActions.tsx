import type { JSX, ReactNode } from "react";

import { createNeeds, GateButton, reasonOf } from "./blocked";
import { clonePath, issuesFromCA } from "./cluster-paths";
import { rollingOut } from "./fleet";
import { Link } from "./router";
import { useListedRun } from "./Runs";
import { useStaging } from "./staging-context";
import type { Cluster } from "./types";
import { MenuGroup, RowMenu } from "./ui";

type HeaderAction = "upgrade" | "scale" | "pause" | "delete";

/**
 * ClusterActions is the row of actions in a cluster's header: one primary action, at most two
 * neutral ones, and one menu that holds the rest, the downloads grouped.
 */
export function ClusterActions({
  note,
  cluster: c,
  can,
  why,
  cloneable,
  headlamp,
  bundling,
  resume,
  onAction,
  onConfig,
  onBundle,
  onCA,
}: {
  cluster: Cluster;
  can: boolean;
  why: string | undefined;
  /** Whether the user may create clusters, this one's settings copied. */
  cloneable: boolean;
  headlamp: string | undefined;
  bundling: boolean;
  resume: ReactNode;
  /** Why an action is off, told in the row of the buttons. */
  note: ReactNode;
  onAction: (action: HeaderAction) => void;
  onConfig: (kind: "kubeconfig" | "talosconfig") => void;
  onBundle: () => void;
  onCA: () => void;
}): JSX.Element {
  const paused = c.paused === true;
  // An open plan's Review plan is then the one primary action.
  const planned = useStaging()?.staged !== undefined;
  // Why an action cannot start: the server's reason for it, else why the cluster's actions are off.
  const offReason = (action: string): string | undefined => reasonOf(c.blocked, action) ?? (can ? undefined : why);
  // The note under the buttons leaves out a reason that only names a run the page shows.
  const told = useListedRun(c.blocked?.["upgrade"]?.link);
  return (
    <div className="page-actions">
      {note}
      {paused ? (
        resume
      ) : (
        <GateButton
          type="button"
          className={planned ? "" : "primary"}
          reason={offReason("upgrade")}
          disabled={!can}
          onClick={() => onAction("upgrade")}
        >
          Upgrade
        </GateButton>
      )}
      <GateButton type="button" reason={offReason("scale")} disabled={!can} onClick={() => onAction("scale")}>
        Scale
      </GateButton>
      {c.allowed.kubeconfig && c.available && (
        <button type="button" data-write onClick={() => onConfig("kubeconfig")}>
          Kubeconfig
        </button>
      )}
      <RowMenu label="More actions" text="More">
        {can && (
          <MenuGroup heading="Change">
            <GateButton
              type="button"
              reason={offReason(paused ? "upgrade" : "pause")}
              disabled={!can}
              onClick={() => onAction(paused ? "upgrade" : "pause")}
            >
              {paused ? "Upgrade" : "Pause"}
            </GateButton>
          </MenuGroup>
        )}
        {!c.deleting &&
          (cloneable ? (
            <Link className="button" to={clonePath(c)}>
              Clone…
            </Link>
          ) : (
            <GateButton reason={createNeeds}>Clone…</GateButton>
          ))}
        {c.allowed.kubeconfig && (
          <MenuGroup heading="Download">
            {c.distribution === "talos" && (
              <button type="button" data-write onClick={() => onConfig("talosconfig")}>
                Talosconfig
              </button>
            )}
            <button type="button" data-write disabled={bundling} onClick={onBundle}>
              {bundling ? "Preparing bundle…" : "Support bundle"}
            </button>
            {issuesFromCA(c) && (
              <button type="button" data-write onClick={onCA}>
                CA certificate
              </button>
            )}
          </MenuGroup>
        )}
        {headlamp !== undefined && (
          <MenuGroup heading="Open">
            <a className="button" href={headlamp} target="_blank" rel="noopener noreferrer">
              Headlamp
            </a>
          </MenuGroup>
        )}
        <hr className="menu-rule" />
        <GateButton
          type="button"
          className="danger"
          reason={offReason("delete")}
          disabled={!can}
          onClick={() => onAction("delete")}
        >
          Delete
        </GateButton>
      </RowMenu>
      {told && rollingOut(c) && <span className="action-reason">Upgrade running</span>}
    </div>
  );
}
