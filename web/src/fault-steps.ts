import { clusterPath } from "./cluster-paths";
import type { Attention, HealthNode, UnwellPod } from "./types";
/** FaultStep is what a health fault adds to the server's words: the words to do it, the command and where to go. */
export interface FaultStep {
  remedy?: string;
  command?: string;
  link?: { label: string; to: string };
}

/** fetchInstaller downloads the installer, which the machine that runs a fix may no longer have. */
export const fetchInstaller = "curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh";

/** caFix is the cure for a token that cannot verify the Proxmox VE API's certificate, wherever the fault shows. */
export const caFix = (node?: string): Pick<FaultStep, "remedy" | "command"> => ({
  remedy:
    node === undefined
      ? "Copy /etc/pve/pve-root-ca.pem from a Proxmox VE node to where the appliance runs. Then run this beside it:"
      : "Run this where the appliance runs:",
  command: [
    fetchInstaller,
    ...(node === undefined ? [] : [`scp root@${node}:/etc/pve/pve-root-ca.pem .`]),
    "sh install.sh --upgrade --proxmox-ca pve-root-ca.pem",
  ].join("\n"),
});

type PlacedNode = Pick<HealthNode, "name" | "role" | "machine"> & { vm?: { id: number; node: string } | undefined };

export interface FaultPlaces {
  online?: string | undefined;
  nodes?: readonly PlacedNode[] | undefined;
}

function etcdDisks(nodes: readonly PlacedNode[] = []): string {
  const vms = nodes.flatMap((n) =>
    n.role === "control-plane" && n.vm !== undefined ? [`${n.machine ?? n.name} (VM ${n.vm.id} on ${n.vm.node})`] : [],
  );
  const which = vms.length > 0 ? `of ${vms.join(", ")}` : "of each control-plane VM";
  return `Move the disks ${which} to a local SSD in Proxmox VE.`;
}

/** withoutInstall drops the server's own sentence on the install command, which the fix shows with its CA file. */
export const withoutInstall = (text: string): string => text.replace(/ On the Proxmox VE node, run .*$/u, "");

/** withoutGrant drops the server's own sentence on granting a privilege, which the fix says once. */
export const withoutGrant = (text: string): string =>
  text.replace(/ Grant (?:it|them) to the token's user under Datacenter, Permissions\.$/u, "");

const logReasons = new Set(["CrashLoopBackOff", "Error"]);
const clockOfNode = /^Proxmox VE node (?<node>\S+) clock is off/u;
const notAnsweringNode = /^(?<node>\S+) not answering$/u;

// podStep is the command to find out why a pod does not run: its last log for one that exits, else what the cluster says of it.
function podStep(pod: UnwellPod): FaultStep {
  const at = `-n ${pod.namespace} ${pod.name}`;
  return { command: logReasons.has(pod.reason) ? `kubectl logs ${at} --previous` : `kubectl describe pod ${at}` };
}

/**
 * faultStep is the fix a health fault opens: a command to run, or a link to where it is done. Undefined
 * where Kubehenge has none to give, so that the fault's button says Details and not Fix.
 */
export function faultStep(
  c: { namespace: string; name: string } & FaultPlaces,
  a: Attention,
  pod: UnwellPod | undefined,
): FaultStep | undefined {
  if (pod !== undefined) {
    return podStep(pod);
  }
  const node = clockOfNode.exec(a.what)?.groups?.["node"];
  if (node !== undefined) {
    return { remedy: `Run this on ${node}:`, command: "timedatectl set-ntp true && chronyc makestep" };
  }
  const away = notAnsweringNode.exec(a.what)?.groups?.["node"];
  if (away !== undefined) {
    return {
      remedy: (a.command ?? "") === "" ? `Check that ${away} answers the other nodes.` : `Run this on ${away}:`,
    };
  }
  switch (a.what) {
    case "Paused": {
      return { link: { label: "Resume", to: `${clusterPath(c.namespace, c.name)}?do=resume` } };
    }
    case "Certificates expire": {
      // A paused cluster replaces no machine, so it is resumed first.
      return /resume/iu.test(a.message ?? "")
        ? { link: { label: "Resume", to: `${clusterPath(c.namespace, c.name)}?do=resume` } }
        : {
            remedy: "Replacing a machine renews its certificates.",
            link: { label: "Open machines", to: clusterPath(c.namespace, c.name, "machines") },
          };
    }
    case "Proxmox VE access refused": {
      return a.message?.includes("certificate") === true ? caFix(c.online) : undefined;
    }
    case "etcd disk slow": {
      return {
        remedy: etcdDisks(c.nodes),
        link: { label: "Open machines", to: clusterPath(c.namespace, c.name, "machines") },
      };
    }
    default: {
      return undefined;
    }
  }
}
