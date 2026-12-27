import { useId, type JSX } from "react";

import { snapshotsOffer, type SnapshotsOffer } from "./create-form";
import type { Cluster } from "./types";
import { Info, useClasses, type Once } from "./ui";
import { flag, record, text } from "./values";

/** snapshotsOn reads whether the cluster's CSI plugin takes volume snapshots. */
export const snapshotsOn = (c: Cluster): boolean => flag(record(c.variables["csi"])["volumeSnapshots"]) === true;

/** csiWith is the cluster's csi variable with volume snapshots switched, the rest as it is. */
export const csiWith = (c: Cluster, on: boolean): Record<string, unknown> => ({
  ...record(c.variables["csi"]),
  volumeSnapshots: on,
});

/** SnapshotsField chooses volume snapshots. One with a problem can be switched off, not on. */
export function SnapshotsField({
  checked,
  onChange,
  problem,
}: {
  checked: boolean;
  onChange: (on: boolean) => void;
  problem: string | undefined;
}): JSX.Element {
  const hint = useId();
  const reason = useId();
  const refused = problem !== undefined;
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={checked}
          disabled={refused && !checked}
          aria-invalid={refused && checked}
          aria-describedby={refused ? `${hint} ${reason}` : hint}
          onChange={(e) => onChange(e.target.checked)}
        />{" "}
        Take volume snapshots
      </label>
      <Info about="volume snapshots">
        Copies only the cluster&apos;s own volumes. Needs ZFS, LVM, LVM-thin, directory or btrfs storage.
      </Info>
      <p className="hint" id={hint}>
        Copies stay on their volume&apos;s node
      </p>
      {refused && (
        <p className={checked ? "field-error" : "hint"} id={reason} role={checked ? "alert" : undefined}>
          {problem}
        </p>
      )}
    </>
  );
}

/** useSnapshotsOffer reads whether an existing cluster may take volume snapshots, and what stands in the way. */
export function useSnapshotsOffer(c: Cluster): SnapshotsOffer & { unread?: Once<unknown> } {
  // Until the classes answer, the row shows that read instead of dropping. The cluster keeps its setting.
  const classes = useClasses();
  const { data } = classes;
  if (data === undefined) {
    return { offered: false, problem: undefined, unread: classes };
  }
  return snapshotsOffer(
    data.find((x) => x.name === c.class),
    text(c.variables["storage"]),
  );
}
