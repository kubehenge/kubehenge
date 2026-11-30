import type { JSX, ReactNode } from "react";

import { issuesFromCA } from "./cluster-paths";
import type { Cluster } from "./types";
import { MenuGroup, RowMenu } from "./ui";

type HeaderAction = "upgrade" | "scale" | "pause" | "delete";

/**
 * ClusterActions is the row of actions in a cluster's header: one primary action, at most two
 * neutral ones, and one menu that holds the rest, the downloads grouped.
 */
export function ClusterActions({
  cluster: c,
  can,
  why,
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
  headlamp: string | undefined;
  bundling: boolean;
  resume: ReactNode;
  onAction: (action: HeaderAction) => void;
  onConfig: (kind: "kubeconfig" | "talosconfig") => void;
  onBundle: () => void;
  onCA: () => void;
}): JSX.Element {
  const paused = c.paused === true;
  return (
    <div className="page-actions">
      {paused ? (
        resume
      ) : (
        <button type="button" className="primary" disabled={!can} title={why} onClick={() => onAction("upgrade")}>
          Upgrade
        </button>
      )}
      <button type="button" disabled={!can} title={why} onClick={() => onAction("scale")}>
        Scale
      </button>
      {c.allowed.kubeconfig && c.available && (
        <button type="button" onClick={() => onConfig("kubeconfig")}>
          Kubeconfig
        </button>
      )}
      <RowMenu label="More actions" text="More">
        {can && (
          <MenuGroup heading="Change">
            <button type="button" onClick={() => onAction(paused ? "upgrade" : "pause")}>
              {paused ? "Upgrade" : "Pause"}
            </button>
          </MenuGroup>
        )}
        {c.allowed.kubeconfig && (
          <MenuGroup heading="Download">
            {c.distribution === "talos" && (
              <button type="button" onClick={() => onConfig("talosconfig")}>
                Talosconfig
              </button>
            )}
            <button type="button" disabled={bundling} onClick={onBundle}>
              {bundling ? "Preparing bundle…" : "Support bundle"}
            </button>
            {issuesFromCA(c) && (
              <button type="button" onClick={onCA}>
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
        <button type="button" className="danger" disabled={!can} title={why} onClick={() => onAction("delete")}>
          Delete
        </button>
      </RowMenu>
    </div>
  );
}
