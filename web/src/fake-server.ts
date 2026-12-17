import { screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { expect, vi } from "vitest";

export interface Answer {
  status?: number;
  body?: unknown;
  text?: string;
}

export type Route = Answer | ((body: unknown) => Answer | Promise<Answer>);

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

const bodiless = new Set([httpAccepted, httpNoContent]);

function pathOf(input: RequestInfo | URL): string {
  if (typeof input === "string") {
    return input;
  }
  return input instanceof URL ? `${input.pathname}${input.search}` : input.url;
}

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

function abortOf(signal: AbortSignal | null | undefined): Promise<never> {
  // oxlint-disable-next-line promise/avoid-new -- settled by the signal's event
  return new Promise((_resolve, reject) => {
    signal?.addEventListener("abort", () => reject(new DOMException("The operation was aborted.", "AbortError")), {
      once: true,
    });
  });
}

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null;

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

function effectOf(setting: string, req: unknown): string {
  if (setting === "cis" || setting === "nodeCustomisation") {
    return "all";
  }
  const pools = isRecord(req) && isRecord(req["pools"]) ? Object.values(req["pools"]) : [];
  return setting === "pools" && pools.some((p) => isRecord(p) && "nodes" in p) ? "workers" : "none";
}

const planPath = /^POST (?<path>.+)\/plan$/u;

const defaults: Record<string, Route> = { "GET /api/classes": { body: [] } };

export function fakeServer(routes: Record<string, Route>, headers: Record<string, string> = {}): Call[] {
  const calls: Call[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init = {}) => {
    const key = `${init.method ?? "GET"} ${pathOf(input)}`;
    const body = bodyOf(init.body);
    calls.push({ key, body, headers: new Headers(init.headers) });
    const plan = planPath.exec(key)?.groups?.["path"];
    const planned = routes[key] === undefined && plan !== undefined ? await planOf(routes, plan, body) : undefined;
    const route = routes[key] ??
      planned ??
      defaults[key] ?? { status: httpNotFound, body: { error: `no route ${key}` } };
    const answer = await Promise.race([answerOf(route, body), abortOf(init.signal)]);
    const status = answer.status ?? httpOK;
    const text =
      answer.text ?? (answer.body === undefined && bodiless.has(status) ? null : JSON.stringify(answer.body ?? {}));
    return new Response(text, { status, headers: { "Content-Type": "application/json", ...headers } });
  });
  return calls;
}

export function held(): { route: () => Promise<Answer>; answer: (a: Answer) => void; fail: (err: Error) => void } {
  let answer: ((a: Answer) => void) | undefined;
  let fail: ((err: Error) => void) | undefined;
  // oxlint-disable-next-line promise/avoid-new -- the only way to it in ES2023
  const given = new Promise<Answer>((resolve, reject) => {
    answer = resolve;
    fail = reject;
  });
  return { route: async () => given, answer: (a) => answer?.(a), fail: (err) => fail?.(err) };
}

export async function acceptProblems(user: UserEvent): Promise<void> {
  const plan = within(screen.getByRole("dialog", { name: "Review plan" }));
  await waitFor(() => expect(plan.queryByText("Checking")).not.toBeInTheDocument());
  const accept = plan.queryByRole("checkbox", { name: "Accept the risks" });
  if (accept !== null) {
    await user.click(accept);
  }
}

export async function applyStaged(user: UserEvent): Promise<void> {
  await user.click(await screen.findByRole("button", { name: "Review plan" }));
  await acceptProblems(user);
  await user.click(within(screen.getByRole("dialog", { name: "Review plan" })).getByRole("button", { name: "Apply" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
}

export const reads = (calls: Call[], key: string): number => calls.filter((c) => c.key === key).length;
