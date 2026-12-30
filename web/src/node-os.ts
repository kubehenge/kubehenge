import type { NodeOS, NodeOSChoice, NodeOSRef } from "./types";
import { filled } from "./ui";

export const nodeOSKey = (o: NodeOSRef): string => `${o.family}-${o.release}${o.fips === true ? "-fips" : ""}`;

export const nodeOSRef = (o: NodeOSRef): NodeOSRef =>
  o.fips === true ? { family: o.family, release: o.release, fips: true } : { family: o.family, release: o.release };

export const choosable = (o: NodeOS): boolean => !filled(o.unreleased);

export function defaultNodeOS<T extends NodeOS>(oses: T[] | undefined): T | undefined {
  return oses?.find((o) => o.default === true) ?? oses?.find((o) => choosable(o));
}

export function findNodeOS<T extends NodeOS>(oses: T[] | undefined, key: string): T | undefined {
  return oses?.find((o) => nodeOSKey(o) === key);
}

const fipsDistributions = new Set(["rke2"]);

export const forDistribution = <T extends NodeOS>(oses: T[], distribution: string): T[] =>
  fipsDistributions.has(distribution) ? oses : oses.filter((o) => o.fips !== true);

export const fipsCNI = "canal";

export function baseTitle(o: NodeOS, oses: NodeOS[] | undefined): string {
  return o.fips === true ? (findNodeOS(oses, nodeOSKey(nodeOSRef({ ...o, fips: false })))?.title ?? o.title) : o.title;
}

const macNames: Record<string, string> = { selinux: "SELinux", apparmor: "AppArmor" };

export const macName = (mac: string): string => macNames[mac] ?? mac;

export function cpuNote(o: NodeOS | undefined, oses: NodeOS[] | undefined): string | undefined {
  const usual = defaultNodeOS(oses)?.cpuType;
  if (o === undefined || usual === undefined || o.cpuType === usual) {
    return undefined;
  }
  return `Needs Proxmox VE nodes with ${o.cpuType} CPUs`;
}

export function nodeOSLabel(o: NodeOSChoice): string {
  if (filled(o.unreleased)) {
    return `${o.title} (not released)`;
  }
  return filled(o.noTemplate) ? `${o.title} (no template yet)` : o.title;
}
