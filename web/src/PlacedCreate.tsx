import { useState, type JSX } from "react";

import { api, firstLocation } from "./api";
import { CreateCluster } from "./CreateCluster";
import { usePlaces } from "./place";
import { PlaceContext } from "./place-context";
import { useQuery } from "./router";
import { clusterKey } from "./start-from";
import type { LocationChoice } from "./types";
import { Field, Skeleton, useOnce } from "./ui";

const usedKey = "kubehenge.location";

function lastUsed(): string {
  try {
    return localStorage.getItem(usedKey) ?? "";
  } catch {
    return "";
  }
}

function keep(id: string): void {
  try {
    localStorage.setItem(usedKey, id);
  } catch {}
}

const usable = (p: LocationChoice): boolean => p.create && p.notReady === undefined;

const optionText = (p: LocationChoice): string => {
  if (p.notReady !== undefined) {
    return `${p.name} (not ready)`;
  }
  return p.create ? p.name : `${p.name} (no right to create)`;
};

export function PlacedCreate({
  canTrust,
  namespaces,
}: {
  canTrust?: boolean | undefined;
  namespaces: string[];
}): JSX.Element {
  const places = usePlaces();
  const from = useQuery("from");
  const clusters = useOnce(async () => (from === null ? [] : api.clusters()));
  const [chosen, setChosen] = useState<string>();
  const copied = clusters.data?.find((c) => clusterKey(c) === from);
  if (places === undefined || (places.length > 0 && from !== null && clusters.data === undefined)) {
    return <Skeleton />;
  }
  if (places.length === 0) {
    return <CreateCluster canTrust={canTrust} namespaces={namespaces} />;
  }
  const preset = copied === undefined ? lastUsed() : (copied.location ?? firstLocation);
  const at =
    chosen ??
    places.find((p) => p.id === preset && usable(p))?.id ??
    places.find((p) => usable(p))?.id ??
    firstLocation;
  const field = (
    <Field label="Proxmox VE">
      {(id) => (
        <select
          id={id}
          value={at}
          onChange={(e) => {
            keep(e.target.value);
            setChosen(e.target.value);
          }}
        >
          {places.map((p) => (
            <option key={p.id} value={p.id} disabled={!usable(p)}>
              {optionText(p)}
            </option>
          ))}
        </select>
      )}
    </Field>
  );
  return (
    <PlaceContext.Provider key={at} value={at}>
      <CreateCluster canTrust={canTrust} namespaces={namespaces} placeField={field} />
    </PlaceContext.Provider>
  );
}
