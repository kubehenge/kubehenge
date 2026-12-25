import { adminPath } from "./admin-views";
import { reasonOf } from "./blocked";
import { rollingOut } from "./fleet";
import { nodeOSKey } from "./node-os";
import type { Block, Cluster, Versions } from "./types";

// parse reads a Kubernetes version, with RKE2's or k3s's build of it.
function parse(v: string): { minor: number; patch: number; build: number } | undefined {
  const g = /^v1\.(?<minor>\d+)\.(?<patch>\d+)(?:\+(?:rke2r|k3s)(?<build>\d+))?$/u.exec(v)?.groups;
  return g ? { minor: Number(g["minor"]), patch: Number(g["patch"]), build: Number(g["build"] ?? 0) } : undefined;
}

// upgradeTargets are the offered versions a cluster may move to: a newer release of its own minor
// version, or of the next one.
export function upgradeTargets(current: string, offered: string[]): string[] {
  const cur = parse(current);
  if (!cur) {
    return [];
  }
  return offered.filter((v) => {
    const t = parse(v);
    if (!t) {
      return false;
    }
    if (t.minor === cur.minor + 1) {
      return true;
    }
    return t.minor === cur.minor && (t.patch > cur.patch || (t.patch === cur.patch && t.build > cur.build));
  });
}

export function versionKey(v: string): number[] {
  const p = parse(v);
  return p ? [p.minor, p.patch, p.build] : [];
}

/** The Templates page, where a newer kubeadm version gets its VM template. */
export const templatesPath = adminPath("templates");

/** versionsAsked names the versions read a cluster's upgrade draws on: its distribution, and a kubeadm one's node OS. */
export const versionsAsked = (c: Cluster): { distribution: string; os: string | undefined } => ({
  distribution: c.distribution,
  os: c.distribution === "kubeadm" && c.nodeOS ? nodeOSKey(c.nodeOS) : undefined,
});

/**
 * noUpgrade says why the upgrade has no version to go to, for the header and search to show before the
 * dialog opens. It is undefined while a version is offered and where another reason already stands.
 */
export function noUpgrade(c: Cluster, offered: Versions | undefined): Block | undefined {
  if (c.paused === true || rollingOut(c) || reasonOf(c.blocked, "upgrade") !== undefined) {
    return undefined;
  }
  if (offered === undefined || offered.error !== undefined) {
    return undefined;
  }
  if (upgradeTargets(c.version, [...offered.versions, ...(offered.older ?? [])]).length > 0) {
    return undefined;
  }
  return c.distribution === "kubeadm"
    ? { why: "No newer VM template", link: templatesPath }
    : { why: "No newer version" };
}
