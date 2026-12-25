import { addressRoom, freeMemory, poolMost, roomLine, usePveNodes } from "./Autoscaling";
import type { Cluster, MachineSize } from "./types";
import { bytes } from "./ui";

const bytesPerMiB = 1_048_576;

/**
 * useNewPoolRoom is what the cluster has room for in a new pool of that many workers of that size:
 * what it has left, how many its node addresses leave, the problem where the workers need more addresses than there
 * are, which the server refuses too, and a warning where they need more memory than the nodes have
 * free. Memory only warns: it frees and fills as other VMs come and go.
 */
export function useNewPoolRoom(
  c: Cluster,
  workers: number,
  size: MachineSize,
): { room: number | undefined; left: string | undefined; addresses: string | undefined; memory: string | undefined } {
  const nodes = usePveNodes();
  // The control planes, each pool at its most and the one spare a rollout needs come first.
  const taken = c.controlPlane.desired + 1 + c.workerPools.reduce((n, p) => n + poolMost(p), 0);
  const have = addressRoom(c);
  const room = have === undefined ? undefined : Math.max(0, have - taken);
  const free = freeMemory(c, nodes);
  const wanted = workers * size.memoryMiB * bytesPerMiB;
  return {
    room,
    left: roomLine(c, nodes),
    addresses:
      room !== undefined && workers > room
        ? `Needs ${taken + workers} node addresses, but there are ${have}. Enter a lower number.`
        : undefined,
    memory:
      free !== undefined && wanted > free
        ? `Needs ${bytes(wanted)} of memory, nodes have ${bytes(free)} free`
        : undefined,
  };
}
