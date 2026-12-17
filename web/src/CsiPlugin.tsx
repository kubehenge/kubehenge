import { useId, type JSX } from "react";

import { api } from "./api";
import { csiOffer, csiOffered, snapshotsOffer, type CSIOffer, type SnapshotsOffer } from "./create-form";
import type { Cluster } from "./types";
import { Info, useClasses, useOnce, type Once } from "./ui";
import { flag, record, text } from "./values";

export const csiOn = (c: Cluster): boolean => flag(record(c.variables["csi"])["datastoreAllocate"]) === true;

export const snapshotsOn = (c: Cluster): boolean => flag(record(c.variables["csi"])["volumeSnapshots"]) === true;

export const csiWith = (
  c: Cluster,
  key: "datastoreAllocate" | "volumeSnapshots",
  on: boolean,
): Record<string, unknown> => ({
  ...record(c.variables["csi"]),
  [key]: on,
});

export function CSIField({
  checked,
  onChange,
  storage,
  problem,
}: {
  checked: boolean;
  onChange: (on: boolean) => void;
  storage: string | undefined;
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
        Newest CSI plugin release
      </label>
      <Info about="the CSI plugin release">
        Without it, the cluster runs the last release that needs only Datastore.AllocateSpace.
      </Info>
      <p className="hint" id={hint}>
        Grants Datastore.Allocate on {storage ?? "its storage"}: delete volumes, change settings
      </p>
      {refused && (
        <p className={checked ? "field-error" : "hint"} id={reason} role={checked ? "alert" : undefined}>
          {problem}
        </p>
      )}
    </>
  );
}

async function anyClusters(): Promise<Cluster[]> {
  try {
    return await api.clusters();
  } catch {
    return [];
  }
}

export function useCSIOffer(c: Cluster): CSIOffer & { unread?: Once<unknown> } {
  const storages = useOnce(api.storages);
  const clusters = useOnce(anyClusters);
  const cls = useClasses().data?.find((x) => x.name === c.class);
  if (csiOffered(cls) && (storages.data === undefined || clusters.data === undefined)) {
    return { offered: false, problem: undefined, unread: storages.data === undefined ? storages : clusters };
  }
  return csiOffer({
    cls,
    storages: storages.data ?? [],
    storage: text(c.variables["storage"]),
    clusters: clusters.data ?? [],
    self: { namespace: c.namespace, name: c.name },
  });
}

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
