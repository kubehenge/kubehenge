import { useEffect, useState } from "react";

import { api } from "./api";
import { coresText, machineMinimums, maxMachine, memoryStepMiB } from "./create-form";
import { sizeOf } from "./MachineFields";
import { whole } from "./network";
import { usePlace } from "./place";
import type { Cluster, ClusterClass, HealthNode, Machine, MachineSize, WorkerPool } from "./types";
import { filled, type Health } from "./ui";

const mibPerGiB = 1024;

export const memoryText = (mib: number): string => (mib % mibPerGiB === 0 ? `${mib / mibPerGiB} GiB` : `${mib} MiB`);

const defaultPool = "md-0";

const defaultLabel = "Workers";

const labelled = (name: string, pools: readonly { name: string }[]): boolean =>
  name === defaultPool && !pools.some((p) => p.name === defaultLabel.toLowerCase());

export const poolLabel = (name: string, pools: readonly { name: string }[]): string =>
  labelled(name, pools) ? defaultLabel : name;

export const isDefaultLabel = (name: string, pools: readonly { name: string }[]): boolean =>
  name.toLowerCase() === defaultLabel.toLowerCase() &&
  pools.some((p) => p.name === defaultPool) &&
  labelled(defaultPool, pools);

export const poolSuffix = (name: string, pools: readonly { name: string }[]): string =>
  labelled(name, pools) ? "" : ` (${name})`;

export const poolSize = (c: Cluster, p: WorkerPool): MachineSize | undefined =>
  p.machine ?? sizeOf(c.variables["workerMachine"]);

export const leastSize = (cls: ClusterClass | undefined, pool: WorkerPool | undefined): MachineSize =>
  machineMinimums(cls, pool === undefined ? "controlPlaneMachine" : "workerMachine");

export function sizeProblem(m: MachineSize, min: MachineSize): string | undefined {
  if (!whole(m.cores, min.cores)) {
    return `At least ${coresText(min.cores)}`;
  }
  if (!whole(m.memoryMiB, min.memoryMiB) || m.memoryMiB % memoryStepMiB !== 0) {
    return `At least ${min.memoryMiB / mibPerGiB} GiB of memory, in steps of ${memoryStepMiB} MiB`;
  }
  if (!whole(m.diskGiB, min.diskGiB)) {
    return `At least ${min.diskGiB} GiB of disk`;
  }
  if (m.cores > maxMachine.cores) {
    return `At most ${maxMachine.cores} cores`;
  }
  if (m.memoryMiB > maxMachine.memoryMiB) {
    return `At most ${memoryText(maxMachine.memoryMiB)} of memory`;
  }
  return m.diskGiB > maxMachine.diskGiB ? `At most ${maxMachine.diskGiB} GiB of disk` : undefined;
}

export function useClass(name: string): ClusterClass | undefined {
  const [cls, setCls] = useState<ClusterClass>();
  const at = usePlace();
  useEffect(() => {
    async function load(): Promise<void> {
      try {
        const classes = await api.classes(at);
        setCls(classes.find((x) => x.name === name));
      } catch {}
    }
    void load();
  }, [name, at]);
  return cls;
}

export function machineStatus(m: Machine, offline = false, node?: HealthNode): { state: Health; text: string } {
  if (offline) {
    return { state: "error", text: "Node offline" };
  }
  if (m.phase === "Deleting") {
    return { state: "deleting", text: m.state ?? "Deleting" };
  }
  if (m.replacing === true) {
    return { state: "progress", text: filled(m.waiting) ? "Replacement waits" : "Replacing" };
  }
  if (filled(m.held)) {
    return { state: "progress", text: "Replacement held" };
  }
  if (node?.down === true) {
    return { state: "error", text: node.silent === true ? "Not reporting" : "Not ready" };
  }
  if (m.ready) {
    return { state: "ok", text: "Ready" };
  }
  if (m.phase === "Failed") {
    return { state: "error", text: "Failed" };
  }
  return { state: "progress", text: m.state ?? "Not ready" };
}
