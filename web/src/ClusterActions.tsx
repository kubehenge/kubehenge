import { type JSX, type ReactNode, useId, useState } from "react";

import { createNeeds, GateButton, ownBlock, Reason, reasonOf } from "./blocked";
import { clonePath, issuesFromCA } from "./cluster-paths";
import { rollingOut } from "./fleet";
import { RestoreDialog } from "./RestoreSecrets";
import { Link } from "./router";
import { useListedRun } from "./Runs";
import { useStaging } from "./staging-context";
import type { Cluster } from "./types";
import { MenuGroup, RowMenu } from "./ui";

type HeaderAction = "upgrade" | "scale" | "pause" | "delete";

// HeaderGate is a header button. One that alone is off has its reason under it, unless the reason
// only names a run the page shows.
function HeaderGate({
  cluster: c,
  can,
  action,
  className,
  reason,
  onAction,
  children,
}: {
  cluster: Cluster;
  can: boolean;
  action: "upgrade" | "scale";
  className?: string;
  reason: string | undefined;
  onAction: (action: HeaderAction) => void;
  children: ReactNode;
}): JSX.Element {
  const listed = useListedRun(c.blocked?.[action]?.link);
  const block = can && !listed ? ownBlock(c, action) : undefined;
  const id = useId();
  const button = (
    <GateButton
      type="button"
      className={className ?? ""}
      reason={reason}
      disabled={!can}
      quiet={block !== undefined}
      describedBy={block === undefined ? undefined : id}
      onClick={() => onAction(action)}
    >
      {children}
    </GateButton>
  );
  return block === undefined ? (
    button
  ) : (
    <span className="action-own">
      {button}
      <span id={id}>
        <Reason block={block} />
      </span>
    </span>
  );
}

function Downloads({
  cluster: c,
  bundling,
  onConfig,
  onBundle,
  onCA,
}: {
  cluster: Cluster;
  bundling: boolean;
  onConfig: (kind: "kubeconfig" | "talosconfig") => void;
  onBundle: () => void;
  onCA: () => void;
}): JSX.Element {
  return (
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
  );
}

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
  const [restoringSecrets, setRestoringSecrets] = useState(false);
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
        <HeaderGate
          cluster={c}
          can={can}
          action="upgrade"
          className={planned ? "" : "primary"}
          reason={offReason("upgrade")}
          onAction={onAction}
        >
          Upgrade
        </HeaderGate>
      )}
      <HeaderGate cluster={c} can={can} action="scale" reason={offReason("scale")} onAction={onAction}>
        Scale
      </HeaderGate>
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
            <button type="button" data-write onClick={() => setRestoringSecrets(true)}>
              Restore Secrets…
            </button>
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
          <Downloads cluster={c} bundling={bundling} onConfig={onConfig} onBundle={onBundle} onCA={onCA} />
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
      {restoringSecrets && <RestoreDialog cluster={c} onClose={() => setRestoringSecrets(false)} />}
    </div>
  );
}
