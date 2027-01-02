import { useContext, type JSX } from "react";

import { api, firstLocation } from "./api";
import { PlaceContext } from "./place-context";
import type { Cluster, CreateRequest, LocationChoice } from "./types";
import { pollCache, pollIdle, usePoll } from "./ui";

export const usePlace = (): string => useContext(PlaceContext);

const placesCache = pollCache<LocationChoice[]>();

export function usePlaces(): LocationChoice[] | undefined {
  const { data, error } = usePoll(api.locationChoices, pollIdle, { cache: placesCache, key: "" });
  return data ?? (error === undefined ? undefined : []);
}

export const placeOf = (places: LocationChoice[], location: string | undefined): LocationChoice | undefined =>
  places.find((p) => p.id === (location === undefined || location === "" ? firstLocation : location));

export function PlaceLine({ location }: { location: string | undefined }): JSX.Element | null {
  const place = placeOf(usePlaces() ?? [], location);
  return place === undefined ? null : <div className="hint">On Proxmox VE {place.name}</div>;
}

export const onSame = (c: Cluster, at: string): boolean =>
  (c.location ?? firstLocation) === (at === "" ? firstLocation : at);

export const onPlace = (req: CreateRequest, at: string): CreateRequest =>
  at === "" || at === firstLocation ? req : { ...req, variables: { ...req.variables, location: at } };
