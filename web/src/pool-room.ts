import { addressRoom, freeMemory, poolMost, roomLine, usePveNodes } from "./Autoscaling";
import type { Cluster, MachineSize } from "./types";
import { bytes } from "./ui";

const bytesPerMiB = 1_048_576;

export function useNewPoolRoom(
  c: Cluster,
  workers: number,
  size: MachineSize,
): { room: number | undefined; left: string | undefined; addresses: string | undefined; memory: string | undefined } {
  const nodes = usePveNodes();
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
