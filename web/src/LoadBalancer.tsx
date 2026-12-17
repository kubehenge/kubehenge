import { useState, type JSX, type ReactNode } from "react";

import { Submit } from "./blocked";
import { CredentialField } from "./CredentialField";
import {
  addressCountIn,
  choiceOf,
  familiesOf,
  hasFamily,
  isRouterID,
  list,
  offNetworkText,
  overlapping,
  parseAddress,
  reservedAddresses,
  spanOf,
  type FamilyChoice,
  type NodeNetwork,
} from "./network";
import type { Cluster } from "./types";
import { Dialog, ErrorBox, Field, stageLabel, useChange } from "./ui";
import { flag, quantity, record, text, texts } from "./values";

export type Implementation = "" | "metallb" | "kube-vip";

const noneText = (distribution: string | undefined): string => (distribution === "k3s" ? "k3s's own" : "None");

export const recommendedImplementation = (addresses: string): Implementation =>
  addresses.trim() === "" ? "" : "metallb";

const recommendedMark = " (recommended)";

const implementationOptions = (
  distribution: string | undefined,
  addresses: string,
): { value: Implementation; label: string }[] => {
  const recommended = recommendedImplementation(addresses);
  const mark = (value: Implementation, label: string): string =>
    value === recommended && (value !== "" || distribution === "k3s") ? label + recommendedMark : label;
  return [
    { value: "", label: mark("", noneText(distribution)) },
    { value: "metallb", label: mark("metallb", "MetalLB") },
    { value: "kube-vip", label: "kube-vip" },
  ];
};

export type Mode = "l2" | "bgp";

const modeOptions: { value: Mode; label: string }[] = [
  { value: "l2", label: "Layer 2 (ARP)" },
  { value: "bgp", label: "BGP" },
];

export const maxASN = 4_294_967_295;

export interface LoadBalancer {
  implementation: Implementation;
  addresses: string[];
  mode: Mode;
  asn: string;
  peers: string;
  routerID: string;
  authenticated: boolean;
}

export interface Router {
  address: string;
  asn: number;
}

const isASN = (n: number): boolean => Number.isInteger(n) && n >= 1 && n <= maxASN;

export function routersOf(typed: string): Router[] | undefined {
  const routers: Router[] = [];
  for (const entry of typed.split(/[\n,]+/u).filter((e) => e.trim() !== "")) {
    const [address = "", asn, ...rest] = entry.trim().split(/\s+/u);
    if (parseAddress(address) === undefined || asn === undefined || rest.length > 0 || !isASN(Number(asn))) {
      return undefined;
    }
    routers.push({ address, asn: Number(asn) });
  }
  return routers;
}

export function loadBalancerOf(v: unknown): LoadBalancer {
  const r = record(v);
  const bgp = record(r["bgp"]);
  const peers = Array.isArray(bgp["peers"]) ? (bgp["peers"] as unknown[]) : [];
  const held = {
    addresses: texts(r["addresses"]) ?? [],
    mode: text(r["mode"]) === "bgp" ? ("bgp" as const) : ("l2" as const),
    asn: String(quantity(bgp["asn"]) ?? ""),
    peers: peers.map((p) => `${text(record(p)["address"]) ?? ""} ${quantity(record(p)["asn"]) ?? ""}`).join("\n"),
    routerID: text(bgp["routerID"]) ?? "",
    authenticated: flag(bgp["authenticated"]) === true,
  };
  if (flag(r["enabled"]) !== true) {
    return { ...held, implementation: "" };
  }
  return { ...held, implementation: text(r["implementation"]) === "kube-vip" ? "kube-vip" : "metallb" };
}

export function loadBalancerVariable(lb: LoadBalancer): Record<string, unknown> | undefined {
  if (lb.implementation === "") {
    return undefined;
  }
  const variable = { enabled: true, implementation: lb.implementation, addresses: lb.addresses };
  if (lb.mode !== "bgp") {
    return variable;
  }
  const peers = routersOf(lb.peers) ?? [];
  return {
    ...variable,
    mode: "bgp",
    bgp: {
      asn: Number(lb.asn),
      peers,
      ...(lb.routerID === "" ? {} : { routerID: lb.routerID }),
      ...(lb.authenticated ? { authenticated: true } : {}),
    },
  };
}

export function loadBalancerText(lb: LoadBalancer, distribution: string | undefined): string {
  if (lb.implementation === "") {
    return noneText(distribution);
  }
  const signed = lb.authenticated ? ", with a password" : "";
  const bgp = lb.mode === "bgp" ? `, over BGP as AS ${lb.asn}${signed}` : "";
  return `${lb.implementation === "kube-vip" ? "kube-vip" : "MetalLB"}, on ${lb.addresses.join(", ")}${bgp}`;
}

const loadBalancerInfo = (distribution: string | undefined): string =>
  `Gives each service of type LoadBalancer an address from the addresses given here. ${
    distribution === "k3s"
      ? "With k3s's own, a service answers on the nodes' own addresses."
      : "With none, a service gets no address."
  }`;

const addressesHint = (families: FamilyChoice, example?: string): string => {
  const like = example ?? (hasFamily(families, "IPv4") ? "10.0.0.100-10.0.0.120" : "2001:db8::100-2001:db8::120");
  return `Free addresses on the nodes' network, like ${like}`;
};

const routedHint = (families: FamilyChoice): string =>
  hasFamily(families, "IPv4")
    ? "Addresses the routers send to the nodes, like 198.51.100.0/28"
    : "Addresses the routers send to the nodes, like 2001:db8:1::/120";

const modeInfo = "BGP also announces the API address, from the control planes. Not on Talos.";

const peersHint = "One per line, like 10.0.0.1 64512";

export const routerIDLabel = "Router ID";

export const routerIDHint = (families: FamilyChoice): string =>
  hasFamily(families, "IPv4") ? "Empty: each node's own IPv4 address" : "Required, like 192.0.2.1";

export const passwordLabel = "BGP password";

export const passwordInfo = "The same password for every router. The cluster waits for it.";

export interface BGPProblems {
  asn?: string;
  peers?: string;
  routerID?: string;
}

export interface BGPContext {
  families: FamilyChoice;
}

export function bgpProblems(lb: Pick<LoadBalancer, "asn" | "peers" | "routerID">, context: BGPContext): BGPProblems {
  const problems: BGPProblems = {};
  if (!isASN(Number(lb.asn))) {
    problems.asn = `Enter a number from 1 to ${maxASN}`;
  }
  const routers = routersOf(lb.peers);
  if (routers === undefined) {
    problems.peers = `Each line needs an ${context.families === "ipv4" ? "IPv4" : "IP"} address and an AS number from 1 to 4294967295`;
  } else if (routers.length === 0) {
    problems.peers = "Enter at least one router";
  } else if (new Set(routers.map((r) => r.address)).size < routers.length) {
    problems.peers = "A router is listed twice";
  } else {
    const own = familiesOf(context.families);
    const foreign = routers.find((r) => {
      const family = parseAddress(r.address)?.family;
      return family === undefined || !own.includes(family);
    });
    if (foreign !== undefined) {
      problems.peers = `${foreign.address} is not of the cluster's address families`;
    }
  }
  if (lb.routerID === "") {
    if (!hasFamily(context.families, "IPv4")) {
      problems.routerID = "IPv6 only needs a router ID like 192.0.2.1";
    }
  } else if (!isRouterID(lb.routerID)) {
    problems.routerID = "Enter a dotted ID like 192.0.2.1, not 0.0.0.0";
  }
  return problems;
}

export interface NodesNetwork {
  families: FamilyChoice;
  gateway: string;
  prefix: number;
  gateway6: string;
  prefix6: number;
  addresses: string[];
  endpoint: string;
}

export function networksOf(
  n: Pick<NodesNetwork, "families" | "gateway" | "prefix" | "gateway6" | "prefix6">,
): NodeNetwork[] {
  return familiesOf(n.families).map((f) =>
    f === "IPv4" ? { gateway: n.gateway, prefix: n.prefix } : { gateway: n.gateway6, prefix: n.prefix6 },
  );
}

export function networkOf(c: Cluster): NodesNetwork {
  const n = record(c.variables["network"]);
  const v6 = record(n["ipv6"]);
  return {
    families: choiceOf(n["ipFamilies"]),
    gateway: text(n["gateway"]) ?? "",
    prefix: quantity(n["prefix"]) ?? 0,
    gateway6: text(v6["gateway"]) ?? "",
    prefix6: quantity(v6["prefix"]) ?? 0,
    addresses: [...(texts(n["addresses"]) ?? []), ...(texts(v6["addresses"]) ?? [])],
    endpoint: text(c.variables["controlPlaneEndpoint"]) ?? "",
  };
}

function holdingReserved(entries: string[], network: NodesNetwork): string | undefined {
  const reserved = networksOf(network).flatMap((net) => {
    const g = parseAddress(net.gateway);
    return g === undefined ? [] : reservedAddresses(g, net.prefix).map((at) => ({ family: g.family, at }));
  });
  return entries.find((e) => {
    const s = spanOf(e);
    return s !== undefined && reserved.some((r) => r.family === s.family && s.first <= r.at && r.at <= s.last);
  });
}

export function addressesProblem(entries: string[], network: NodesNetwork, routed = false): string | undefined {
  if (entries.length === 0) {
    return "Enter at least one address, range or network";
  }
  const own = familiesOf(network.families);
  const foreign = entries.find((e) => {
    const s = spanOf(e);
    return s !== undefined && !own.includes(s.family);
  });
  if (foreign !== undefined) {
    return `${foreign} is not of the cluster's address families`;
  }
  const networks = networksOf(network).map((n) => ({ gateway: n.gateway, prefix: routed ? 0 : n.prefix }));
  const { bad } = addressCountIn(entries, networks);
  if (bad !== undefined) {
    return routed ? `${bad} is not an address, range or network` : offNetworkText(bad);
  }
  const reserved = holdingReserved(entries, network);
  if (reserved !== undefined) {
    return `${reserved} includes the network or broadcast address`;
  }
  const taken: [string, string[]][] = [
    ["the node addresses", network.addresses],
    ["the API address", [network.endpoint]],
    ["the gateway", networksOf(network).map((n) => n.gateway)],
  ];
  for (const [what, others] of taken) {
    const clash = overlapping(entries, others);
    if (clash !== undefined) {
      return `${clash} overlaps ${what}`;
    }
  }
  for (const [i, e] of entries.entries()) {
    if (overlapping([e], entries.slice(i + 1)) !== undefined) {
      return `${e} overlaps another entry`;
    }
  }
  return undefined;
}

export interface LoadBalancerValue {
  implementation: Implementation;
  addresses: string;
  mode: Mode;
  asn: string;
  peers: string;
  routerID: string;
  authenticated: boolean;
}

export interface LoadBalancerErrors {
  addresses?: string | undefined;
  asn?: string | undefined;
  peers?: string | undefined;
  routerID?: string | undefined;
}

export const bgpOffered = (distribution: string | undefined, implementation: Implementation): boolean =>
  implementation === "metallb" && distribution !== "talos";

export function LoadBalancerFields({
  distribution,
  families,
  value,
  errors,
  onChange,
  password,
  example,
  rangeOffered = false,
}: {
  distribution: string | undefined;
  rangeOffered?: boolean;
  example?: string | undefined;
  families: FamilyChoice;
  value: LoadBalancerValue;
  errors: LoadBalancerErrors;
  onChange: (patch: Partial<LoadBalancerValue>) => void;
  password: ReactNode;
}): JSX.Element {
  const options = implementationOptions(distribution, value.addresses);
  const bgp = value.mode === "bgp" && bgpOffered(distribution, value.implementation);
  const off = value.implementation === "" && distribution !== "k3s";
  let addressesNote = bgp ? routedHint(families) : addressesHint(families, example);
  if (off) {
    addressesNote = "Choose a load balancer first";
  }
  return (
    <>
      <Field label="Load balancer" info={loadBalancerInfo(distribution)}>
        {(id) => (
          <select
            id={id}
            value={value.implementation}
            onChange={(e) => onChange({ implementation: options.find((o) => o.value === e.target.value)?.value ?? "" })}
          >
            {options.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
        )}
      </Field>
      {bgpOffered(distribution, value.implementation) && (
        <Field label="Announce protocol" info={modeInfo}>
          {(id) => (
            <select
              id={id}
              value={value.mode}
              onChange={(e) => onChange({ mode: modeOptions.find((o) => o.value === e.target.value)?.value ?? "l2" })}
            >
              {modeOptions.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
          )}
        </Field>
      )}
      {(value.implementation !== "" || rangeOffered) && (
        <Field label="Load-balancer addresses" hint={addressesNote} error={errors.addresses}>
          {(id) => (
            <textarea
              id={id}
              rows={2}
              disabled={off}
              value={value.addresses}
              onChange={(e) => onChange({ addresses: e.target.value })}
            />
          )}
        </Field>
      )}
      {bgp && (
        <>
          <Field label="Cluster AS number" error={errors.asn}>
            {(id) => (
              <input
                id={id}
                inputMode="numeric"
                value={value.asn}
                onChange={(e) => onChange({ asn: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="Routers" hint={peersHint} error={errors.peers}>
            {(id) => (
              <textarea id={id} rows={2} value={value.peers} onChange={(e) => onChange({ peers: e.target.value })} />
            )}
          </Field>
          <Field label={routerIDLabel} hint={routerIDHint(families)} error={errors.routerID}>
            {(id) => (
              <input id={id} value={value.routerID} onChange={(e) => onChange({ routerID: e.target.value.trim() })} />
            )}
          </Field>
          <label className="check">
            <input
              type="checkbox"
              checked={value.authenticated}
              onChange={(e) => onChange({ authenticated: e.target.checked })}
            />{" "}
            Use a BGP password
          </label>
          {value.authenticated && password}
        </>
      )}
    </>
  );
}

export function loadBalancerProblems(
  value: LoadBalancerValue,
  distribution: string | undefined,
  network: NodesNetwork,
): LoadBalancerErrors {
  if (value.implementation === "") {
    return {};
  }
  const bgp = value.mode === "bgp" && bgpOffered(distribution, value.implementation);
  return {
    addresses: addressesProblem(list(value.addresses), network, bgp),
    ...(bgp ? bgpProblems(value, { families: network.families }) : {}),
  };
}

export const loadBalancerFrom = (value: LoadBalancerValue, distribution: string | undefined): LoadBalancer => ({
  ...value,
  addresses: list(value.addresses),
  mode: value.mode === "bgp" && bgpOffered(distribution, value.implementation) ? "bgp" : "l2",
});

export function LoadBalancerDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const held = record(c.variables["loadBalancer"]);
  const current = loadBalancerOf(held);
  const [value, setValue] = useState<LoadBalancerValue>({ ...current, addresses: current.addresses.join(", ") });
  const [touched, setTouched] = useState<Set<string>>(new Set());
  const { busy, error, send } = useChange(c, onClose);
  const next = loadBalancerFrom(value, c.distribution);
  const problems = loadBalancerProblems(value, c.distribution, networkOf(c));
  const invalid = Object.values(problems).some((p) => p !== undefined);
  const shown = (key: string, problem: string | undefined): string | undefined =>
    touched.has(key) ? problem : undefined;
  const changed = JSON.stringify(loadBalancerVariable(next)) !== JSON.stringify(loadBalancerVariable(current));
  return (
    <Dialog
      title="Edit load balancer"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { loadBalancer: loadBalancerVariable(next) ?? { ...held, enabled: false } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={invalid}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <LoadBalancerFields
        distribution={c.distribution}
        families={networkOf(c).families}
        value={value}
        errors={{
          addresses: shown("addresses", problems.addresses),
          asn: shown("asn", problems.asn),
          peers: shown("peers", problems.peers),
          routerID: shown("routerID", problems.routerID),
        }}
        onChange={(patch) => {
          setValue((was) => ({ ...was, ...patch }));
          setTouched((was) => new Set([...was, ...Object.keys(patch)]));
        }}
        password={
          <CredentialField
            label={passwordLabel}
            hint={passwordInfo}
            purpose="bgp"
            cluster={{ namespace: c.namespace, name: c.name }}
            keys={[{ key: "password", label: "Password" }]}
          />
        }
      />
      <ErrorBox message={error} />
    </Dialog>
  );
}
