import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton, reasonOf } from "./blocked";
import { addonConflictCondition, windowTime } from "./fleet";
import type { AddonChange, Cluster } from "./types";
import { Detail, Dialog, ErrorBox, Said, errorMessage, filled } from "./ui";

/** changeText is one waiting change. Equal versions mean only the add-on's values change. */
export const changeText = (c: AddonChange): string => {
  const addon = c.addon.charAt(0).toUpperCase() + c.addon.slice(1);
  if (c.from === c.to) {
    return `${addon}: new values`;
  }
  return `${c.addon === c.chart ? addon : `${addon}: ${c.chart}`} ${c.from} to ${c.to}`;
};

/**
 * AddonChangesWaiting lists the add-on chart changes that wait for the upgrade window, with a
 * button that applies them now. It shows nothing while none wait.
 */
export function AddonChangesWaiting({
  cluster: c,
  can,
  why,
  onApplied,
}: {
  cluster: Cluster;
  can: boolean;
  why?: string | undefined;
  onApplied: () => void;
}): JSX.Element | null {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const waiting = c.addonChanges;
  if (waiting === undefined || waiting.changes.length === 0) {
    return null;
  }
  const apply = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.applyAddonChanges(c.namespace, c.name);
      setAsking(false);
      onApplied();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="box addon-changes" aria-label="Add-on changes">
      <div className="addon-changes-text">
        <h3>Add-on changes</h3>
        <ul>
          {waiting.changes.map((x) => (
            <li key={`${x.addon}/${x.chart}`}>{changeText(x)}</li>
          ))}
        </ul>
        <p className="muted">Applies at {windowTime(c, waiting.opens)}, when the upgrade window opens.</p>
      </div>
      {c.allowed.change && (
        <GateButton
          disabled={!can || busy}
          reason={reasonOf(c.blocked, "addonChanges") ?? why}
          onClick={() => setAsking(true)}
        >
          Apply now…
        </GateButton>
      )}
      {asking && (
        <Dialog
          title="Apply add-on changes"
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void apply();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy}>
                Apply now
              </button>
            </>
          }
        >
          <p>These upgrade now, not at {windowTime(c, waiting.opens)}.</p>
          <ul>
            {waiting.changes.map((x) => (
              <li key={`${x.addon}/${x.chart}`}>{changeText(x)}</li>
            ))}
          </ul>
          <ErrorBox message={error} />
        </Dialog>
      )}
    </section>
  );
}

/** AddonConflict says an add-on is not installed because the cluster holds an install of that software. */
export function AddonConflict({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const found = c.conditions.find((x) => x.type === addonConflictCondition && x.status === "True");
  if (found === undefined) {
    return null;
  }
  return (
    <div className="warning held-up">
      <strong>Add-on conflict</strong>
      {filled(found.message) && (
        <Detail>
          <Said text={found.message} />
        </Detail>
      )}
    </div>
  );
}
