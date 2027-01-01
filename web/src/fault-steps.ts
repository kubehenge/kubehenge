import { clusterPath } from "./cluster-paths";
import type { Attention, HealthNode, UnwellPod } from "./types";

export interface FaultStep {
  remedy?: string;
  command?: string;
  link?: { label: string; to: string };
}

export const fetchInstaller = "curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh";

export const caFix = (node?: string): Pick<FaultStep, "remedy" | "command"> => ({
  remedy: `If Proxmox VE's own CA is not trusted, run as root on the appliance's node${node === undefined ? "" : `, ${node}`}:`,
  command: [fetchInstaller, "sh install.sh --upgrade --proxmox-ca /etc/pve/pve-root-ca.pem"].join("\n"),
});

type PlacedNode = Pick<HealthNode, "name" | "role" | "machine"> & { vm?: { id: number; node: string } | undefined };

export interface FaultPlaces {
  online?: string | undefined;
  nodes?: readonly PlacedNode[] | undefined;
  applianceNode?: string | undefined;
}

function etcdDisks(nodes: readonly PlacedNode[] = []): string {
  const vms = nodes.flatMap((n) =>
    n.role === "control-plane" && n.vm !== undefined ? [`${n.machine ?? n.name} (VM ${n.vm.id} on ${n.vm.node})`] : [],
  );
  const which = vms.length > 0 ? `of ${vms.join(", ")}` : "of each control-plane VM";
  return `Move the disks ${which} to a local SSD in Proxmox VE.`;
}

export const withoutInstall = (text: string): string => text.replace(/ On the Proxmox VE node, run .*$/u, "");

export const withoutGrant = (text: string): string =>
  text
    .replace(/ Grant (?:it|them) to the token's user under Datacenter, Permissions\.$/u, "")
    .replace(/ Or apply the management cluster again\.$/u, "");

const logReasons = new Set(["CrashLoopBackOff", "Error"]);
const clockOfNode = /^(?<node>\S+) clock off$/u;
const notAnsweringNode = /^(?<node>\S+) (?:not answering|certificate not trusted)$/u;

function podStep(pod: UnwellPod): FaultStep {
  const at = `-n ${pod.namespace} ${pod.name}`;
  return { command: logReasons.has(pod.reason) ? `kubectl logs ${at} --previous` : `kubectl describe pod ${at}` };
}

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
      return /resume/iu.test(a.message ?? "")
        ? { link: { label: "Resume", to: `${clusterPath(c.namespace, c.name)}?do=resume` } }
        : {
            remedy: "Replacing a machine renews its certificates.",
            link: { label: "Open machines", to: clusterPath(c.namespace, c.name, "machines") },
          };
    }
    case "Proxmox VE certificate not trusted": {
      return caFix(c.applianceNode);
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
