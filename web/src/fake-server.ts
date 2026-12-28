import { screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { expect, vi } from "vitest";

import { classBridges, classStorages } from "./create-form";
import type { ClusterClass } from "./types";
import { sole } from "./ui";
import { record, records, text as str, texts } from "./values";

/** What a route answers: a status, 200 unless given, and a JSON body or else a text. */
export interface Answer {
  status?: number;
  body?: unknown;
  text?: string;
}

/** A route answers as given, or works its answer out from the request's JSON body. */
export type Route = Answer | ((body: unknown) => Answer | Promise<Answer>);

/** A request the page made. */
export interface Call {
  key: string;
  body: unknown;
  headers: Headers;
}

const httpOK = 200;
const httpAccepted = 202;
const httpNoContent = 204;
const httpBadRequest = 400;
const httpNotFound = 404;

// Statuses whose answer may have no body at all.
const bodiless = new Set([httpAccepted, httpNoContent]);

function pathOf(input: RequestInfo | URL): string {
  if (typeof input === "string") {
    return input;
  }
  return input instanceof URL ? `${input.pathname}${input.search}` : input.url;
}

// bodyOf is what a request carried: JSON as it is, and a multipart form as each field's values, a
// file by its name.
function bodyOf(body: BodyInit | null | undefined): unknown {
  if (typeof body === "string") {
    return JSON.parse(body);
  }
  if (body instanceof FormData) {
    const fields = new Set(body.keys());
    return Object.fromEntries(
      [...fields].map((k) => [k, body.getAll(k).map((v) => (typeof v === "string" ? v : v.name))]),
    );
  }
  return undefined;
}

const answerOf = async (route: Route, body: unknown): Promise<Answer> =>
  typeof route === "function" ? route(body) : route;

// abortOf fails once a request's signal aborts, as a browser's fetch does however long the server takes.
function abortOf(signal: AbortSignal | null | undefined): Promise<never> {
  // oxlint-disable-next-line promise/avoid-new -- settled by the signal's event
  return new Promise((_resolve, reject) => {
    signal?.addEventListener("abort", () => reject(new DOMException("The operation was aborted.", "AbortError")), {
      once: true,
    });
  });
}

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null;

// The settings a change names, as the server lists those it plans.
function settingsOf(req: unknown): string[] {
  if (!isRecord(req)) {
    return [];
  }
  const topology = [
    "version",
    "controlPlaneReplicas",
    "workerPools",
    "pools",
    "autoscaling",
    "controlPlaneTimeouts",
  ].filter((k) => k in req);
  return [...topology, ...Object.keys(isRecord(req["variables"]) ? req["variables"] : {})];
}

/**
 * planOf answers a cluster's plan as the server would, from the routes a test gives the cluster:
 * refused as its change route refuses, else with the cluster as that route answers it, or as its
 * read does, and every setting the change names. It replaces no machine.
 */
async function planOf(routes: Record<string, Route>, path: string, body: unknown): Promise<Answer | undefined> {
  const change = routes[`PATCH ${path}`];
  if (change === undefined) {
    return undefined;
  }
  const answer = await answerOf(change, body);
  if ((answer.status ?? httpOK) >= httpBadRequest) {
    return answer;
  }
  const read = routes[`GET ${path}`];
  const shown = read === undefined ? undefined : await answerOf(read, undefined);
  const cluster = isRecord(answer.body) && "variables" in answer.body ? answer.body : shown?.body;
  return {
    body: { cluster, changes: settingsOf(body).map((setting) => ({ setting, effect: effectOf(setting, body) })) },
  };
}

// What the server's plan says a setting does to the machines: CIS hardening and the node
// customisation replace every one, a pool's labels and taints its workers.
function effectOf(setting: string, req: unknown): string {
  if (setting === "cis" || setting === "nodeCustomisation") {
    return "all";
  }
  const pools = isRecord(req) && isRecord(req["pools"]) ? Object.values(req["pools"]) : [];
  return setting === "pools" && pools.some((p) => isRecord(p) && "nodes" in p) ? "workers" : "none";
}

const planPath = /^POST (?<path>.+)\/plan$/u;

type Reading = (path: string) => Promise<unknown>;

// readingOf is what a test's GET route answers, or nothing where it has none or refuses.
const readingOf =
  (routes: Record<string, Route>): Reading =>
  async (path) => {
    const route = routes[`GET ${path}`] ?? Object.entries(routes).find(([k]) => k.startsWith(`GET ${path}?`))?.[1];
    const answer = route === undefined ? undefined : await answerOf(route, undefined);
    return answer !== undefined && (answer.status ?? httpOK) < httpBadRequest ? answer.body : undefined;
  };

const hasGateway = (b: Record<string, unknown>): boolean => Boolean(b["gateway"] ?? b["gateway6"]);

// The bridge the server chooses, and its network on a node.
async function networkOf(
  get: Reading,
  cls: ClusterClass | undefined,
  given: string,
): Promise<{ bridge: string; network?: Record<string, unknown> }> {
  const online = records(await get("/api/proxmox/nodes")).filter((node) => node["online"] === true);
  const nodes = await Promise.all(
    online.map(async (node) => {
      const at = `/api/proxmox/nodes/${str(node["node"]) ?? ""}`;
      const dns = record(await get(`${at}/dns`));
      return { dns, bridges: records(await get(`${at}/bridges`)) };
    }),
  );
  const bridges = nodes.flatMap((n) => n.bridges);
  const bridge = given === "" ? chosenBridge(bridges, classBridges(cls)) : given;
  if (bridge === "") {
    return { bridge };
  }
  const named = bridges.filter((b) => b["bridge"] === bridge);
  const chosen = named.find((b) => hasGateway(b)) ?? named[0];
  const on = record(chosen);
  const resolver = record(nodes.find((n) => n.bridges.some((b) => b === chosen))?.dns);
  const domains = cls?.searchDomains ?? [];
  return {
    bridge,
    network: {
      bridge,
      prefix: Number(str(on["cidr"])?.split("/")[1] ?? "24"),
      gateway: str(on["gateway"]) ?? "",
      dnsServers: (texts(resolver["servers"]) ?? []).filter((d) => !d.includes(":")),
      searchDomains: domains.length > 0 ? domains : (str(resolver["search"]) ?? "").split(/[\s,]+/u).filter(Boolean),
    },
  };
}

// The only usable bridge, else the first that reaches a gateway.
function chosenBridge(bridges: Record<string, unknown>[], allowed: string[] | undefined): string {
  const usable = [
    ...new Set([
      ...bridges.filter((b) => b["usable"] === true).map((b) => str(b["bridge"]) ?? ""),
      ...(allowed ?? []).filter((a) => !bridges.some((b) => b["bridge"] === a)),
    ]),
  ].filter((name) => allowed?.includes(name) ?? true);
  const uplink = usable.find((name) => bridges.some((b) => b["bridge"] === name && hasGateway(b)));
  return sole(usable) ?? uplink ?? "";
}

async function storageOf(get: Reading, cls: ClusterClass | undefined): Promise<string | undefined> {
  const usable = records(await get("/api/proxmox/storages"))
    .filter((s) => s["usable"] === true)
    .map((s) => str(s["storage"]) ?? "")
    .filter((name) => classStorages(cls)?.includes(name) ?? true);
  return sole([...new Set(usable)]);
}

async function talosOf(get: Reading, distribution: string): Promise<string | undefined> {
  return distribution === "talos" ? texts(record(await get("/api/talos/releases"))["templates"])?.[0] : undefined;
}

async function rancherOf(get: Reading): Promise<boolean> {
  const clusters = records(await get("/api/clusters"));
  return clusters.some((c) => record(record(c["variables"])["rancher"])["install"] === true);
}

// The proposal the server would make of a test's routes, for a test that gives none of its own.
async function proposalOf(routes: Record<string, Route>, req: unknown): Promise<Answer> {
  const get = readingOf(routes);
  const asked = record(req);
  const distribution = str(asked["distribution"]) ?? "";
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- a test's classes are what its route answers
  const classes = records(await get("/api/classes")) as unknown as ClusterClass[];
  const cls = classes.find((c) => c.distribution === distribution);
  const nodeOS = str(asked["nodeOS"]);
  const query = nodeOS === undefined ? "" : `?nodeOS=${nodeOS}`;
  const offered = record(await get(`/api/versions/${distribution}${query}`));
  const { bridge, network } = await networkOf(get, cls, str(asked["bridge"]) ?? "");
  const storage = await storageOf(get, cls);
  const talos = await talosOf(get, distribution);
  const variables = {
    ...(talos === undefined ? {} : { talosVersion: talos }),
    ...(storage === undefined ? {} : { storage }),
    ...(network === undefined ? {} : { network }),
    ...(cls?.registryMirrors === undefined ? {} : { registryMirrors: cls.registryMirrors }),
    ...((await rancherOf(get)) ? {} : { rancher: { register: false } }),
  };
  return {
    body: {
      cluster: {
        name: "cluster",
        class: cls?.name ?? "",
        version: str(offered["stable"]) ?? texts(offered["versions"])?.[0] ?? "",
        controlPlaneReplicas: 1,
        workerReplicas: 1,
        variables,
      },
      choices: bridge === "" ? [] : [{ field: "bridge", value: bridge }],
    },
  };
}

const proposalKey = "POST /api/clusters/proposal";

// What the server answers unless a test says otherwise. A cluster's options and dialogs wait for
// the classes, so a test that names none is answered that there are none.
const defaults: Record<string, Route> = {
  "GET /api/classes": { body: [] },
  "GET /api/assistants/requests": { body: { requests: [] } },
};

/**
 * fakeServer answers fetch from routes keyed by "METHOD path" and records the requests made. It
 * reads routes and headers as each request comes, so a test changes what the server says by
 * changing them.
 */
export function fakeServer(routes: Record<string, Route>, headers: Record<string, string> = {}): Call[] {
  const calls: Call[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init = {}) => {
    const key = `${init.method ?? "GET"} ${pathOf(input)}`;
    const body = bodyOf(init.body);
    calls.push({ key, body, headers: new Headers(init.headers) });
    const plan = planPath.exec(key)?.groups?.["path"];
    const planned = routes[key] === undefined && plan !== undefined ? await planOf(routes, plan, body) : undefined;
    const proposed = routes[key] === undefined && key === proposalKey ? await proposalOf(routes, body) : undefined;
    const route = routes[key] ??
      planned ??
      proposed ??
      defaults[key] ?? { status: httpNotFound, body: { error: `no route ${key}` } };
    const answer = await Promise.race([answerOf(route, body), abortOf(init.signal)]);
    const status = answer.status ?? httpOK;
    const text =
      answer.text ?? (answer.body === undefined && bodiless.has(status) ? null : JSON.stringify(answer.body ?? {}));
    return new Response(text, { status, headers: { "Content-Type": "application/json", ...headers } });
  });
  return calls;
}

/**
 * held is a route whose answer waits until the test gives it or fails it, as a slow request or one
 * the network loses.
 */
export function held(): { route: () => Promise<Answer>; answer: (a: Answer) => void; fail: (err: Error) => void } {
  let answer: ((a: Answer) => void) | undefined;
  let fail: ((err: Error) => void) | undefined;
  // A promise settled from outside, as Promise.withResolvers makes one from ES2024 on.
  // oxlint-disable-next-line promise/avoid-new -- the only way to it in ES2023
  const given = new Promise<Answer>((resolve, reject) => {
    answer = resolve;
    fail = reject;
  });
  return { route: async () => given, answer: (a) => answer?.(a), fail: (err) => fail?.(err) };
}

/** acceptBox matches the name of a plan's box that accepts its problems. */
export const acceptBox = /^(?:Upgrade|Apply) (?:although|despite) /u;

/** acceptProblems ticks the box a plan asks for once its checks found a problem, after they are read. */
export async function acceptProblems(user: UserEvent): Promise<void> {
  const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
  await waitFor(() => expect(plan.queryByText("Checking")).not.toBeInTheDocument());
  const accept = plan.queryByRole("checkbox", { name: acceptBox });
  if (accept !== null) {
    await user.click(accept);
  }
}

/** applyStaged reviews the plan of what a cluster's page has staged and applies it. */
export async function applyStaged(user: UserEvent): Promise<void> {
  await user.click(await screen.findByRole("button", { name: "Review plan" }));
  await acceptProblems(user);
  await user.click(within(screen.getByRole("dialog", { name: "Review plan" })).getByRole("button", { name: "Apply" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
}

/** reads counts the requests made with a key. */
export const reads = (calls: Call[], key: string): number => calls.filter((c) => c.key === key).length;
