import { useId, type JSX } from "react";

import { snapshotsOffer, type SnapshotsOffer } from "./create-form";
import type { Cluster } from "./types";
import { Info, useClasses, type Once } from "./ui";
import { flag, record, text } from "./values";

export const snapshotsOn = (c: Cluster): boolean => flag(record(c.variables["csi"])["volumeSnapshots"]) === true;

export const csiWith = (c: Cluster, on: boolean): Record<string, unknown> => ({
  ...record(c.variables["csi"]),
  volumeSnapshots: on,
});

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

export function useSnapshotsOffer(c: Cluster): SnapshotsOffer & { unread?: Once<unknown> } {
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
