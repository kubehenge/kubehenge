import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { expectNoViolations } from "./axe";
import { createNeeds } from "./blocked";
import { newForm, request, servicesKeys, summary, withClass, withServices, withTicks } from "./create-form";
import { fakeServer, type Route } from "./fake-server";
import { ticksFrom } from "./ServiceTicks";
import type { ClusterClass, SharedServices } from "./types";

const defaults = { name: "services", nodes: 1, memoryMiB: 4096, cores: 2, registryGiB: 50 };

const none: SharedServices = { exists: false, defaults };

const ready: SharedServices = {
  exists: true,
  cluster: { namespace: "clusters", name: "services" },
  state: "ready",
  address: "10.0.0.5",
  ca: "CA",
  registry: { enabled: true, sizeGiB: 50, address: "10.0.0.5:32380" },
  defaults,
};

const lost: SharedServices = {
  ...ready,
  exists: false,
  state: "lost",
  hostname: "registry.example.org",
  registry: { enabled: true, address: "registry.example.org:32380" },
};

const open = (routes: Record<string, Route>, may = true) => {
  window.history.replaceState(null, "", "/administration/services");
  const calls = fakeServer({
    "GET /api/session": { body: { user: "alice@pve", csrf: "c1", canCreate: may, canUseTargetKeys: may } },
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
    ...routes,
  });
  return { calls, ...render(<App />) };
};

describe("the Services page", () => {
  it("offers the set up, and opens the create form", async () => {
    const { container } = open({ "GET /api/services": { body: none } });
    const setUp = await screen.findByRole("button", { name: "Set up" });
    await expectNoViolations(container, "services, not set up");
    const user = userEvent.setup();
    await user.click(screen.getByRole("checkbox", { name: "Argo CD" }));
    await user.click(setUp);
    expect(window.location.pathname + window.location.search).toBe(
      "/clusters/new?services=new&with=registry,backups,metrics,logs",
    );
  });

  it("says why before any form to a person who cannot create", async () => {
    open({ "GET /api/services": { body: none } }, false);
    const setUp = await screen.findByRole("button", { name: "Set up" });
    expect(setUp).toHaveAttribute("aria-disabled", "true");
    expect(screen.getAllByText(createNeeds)[0]).toBeInTheDocument();
    await userEvent.setup().click(setUp);
    expect(window.location.pathname).toBe("/administration/services");
  });

  it("shows the registry, and the password on request", async () => {
    const { calls, container } = open({
      "GET /api/services": { body: ready },
      "GET /api/services/push": { body: { password: "hunter2" } },
    });
    await expect(screen.findByText("docker login 10.0.0.5:32380 -u push")).resolves.toBeInTheDocument();
    expect(screen.getByText("docker push 10.0.0.5:32380/local/my-app:1.0")).toBeInTheDocument();
    expect(screen.getByText("Anyone on the network can pull.")).toBeInTheDocument();
    expect(calls.map((c) => c.key)).not.toContain("GET /api/services/push");
    await userEvent.setup().click(screen.getByRole("button", { name: "Show password" }));
    await expect(screen.findByText("hunter2")).resolves.toBeInTheDocument();
    await expectNoViolations(container, "services, ready");
  });

  it("forgets a lost cluster's address after one confirmation", async () => {
    const { calls, container } = open({
      "GET /api/services": { body: lost },
      "DELETE /api/services": { status: 204 },
    });
    const user = userEvent.setup();
    await expect(screen.findByText("Cluster deleted")).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Forget" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent("the CA and the push password are lost");
    await expectNoViolations(container, "services, forget");
    await user.click(within(dialog).getByRole("button", { name: "Forget" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("DELETE /api/services"));
  });

  it("grows a full registry, and only grows it", async () => {
    const holder = {
      namespace: "clusters",
      name: "services",
      class: "kubehenge-talos",
      distribution: "talos",
      version: "v1.37.1",
      generation: 3,
      created: new Date().toISOString(),
      deleting: false,
      phase: "Provisioned",
      available: true,
      conditions: [],
      controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
      workers: { desired: 0, ready: 0, available: 0, upToDate: 0 },
      workerPools: [],
      variables: { servicesHost: { registry: { enabled: true, sizeGiB: 50 } } },
      pool: "/pool/kubehenge/clusters.services",
      allowed: { change: true, kubeconfig: false },
    };
    const { calls, container } = open({
      "GET /api/services": { body: { ...ready, state: "full" } },
      "GET /api/clusters": { body: [holder] },
      "PATCH /api/clusters/clusters/services": { body: holder },
    });
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Change" }));
    const dialog = screen.getByRole("dialog");
    const size = within(dialog).getByLabelText("New size, GiB");
    await user.type(size, "50");
    expect(dialog).toHaveTextContent("Enter 51 to 16384 GiB");
    await user.clear(size);
    await user.type(size, "100");
    await expectNoViolations(container, "services, change disk size");
    await user.click(within(dialog).getByRole("button", { name: "Change" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PATCH /api/clusters/clusters/services")?.body).toStrictEqual({
        variables: { servicesHost: { registry: { enabled: true, sizeGiB: 100 } } },
      }),
    );
  });

  it("offers neither Create again nor Forget while the cluster is being deleted", async () => {
    open({ "GET /api/services": { body: { ...lost, state: "deleting" } } });
    await expect(screen.findByText("Deleting")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Create again" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Forget" })).not.toBeInTheDocument();
  });

  it("offers Retry when the read fails", async () => {
    open({ "GET /api/services": { status: 500, body: { error: "no answer" } } });
    await expect(screen.findByRole("button", { name: "Try now" })).resolves.toBeInTheDocument();
  });
});

const kept = (k: Parameters<typeof servicesKeys.has>[0]): boolean => servicesKeys.has(k);

describe("the create form of a services cluster", () => {
  const talos: ClusterClass = {
    name: "kubehenge-talos",
    distribution: "talos",
    versionFormat: { pattern: ".*" },
    annotations: {},
    variables: ["servicesHost", "controlPlaneMachine"].map((name) => ({
      name,
      required: false,
      schema: { type: "object" },
    })),
  };

  it("is sized and filled in from the ticks, and keeps that through a class change", () => {
    const form = withClass(withServices(newForm(), none, false), talos, kept);
    expect(form).toMatchObject({ name: "services", controlPlaneReplicas: 1, workerReplicas: 0 });
    expect(form.controlPlaneMachine).toMatchObject({ cores: 4, memoryMiB: 12_288 });
    expect(request(form, talos).variables["servicesHost"]).toStrictEqual({
      registry: { enabled: true, sizeGiB: 50 },
      backups: { enabled: true },
      metrics: true,
      logs: true,
      gitops: true,
    });
    const small = withTicks(form, ticksFrom("registry,backups"));
    expect(small.controlPlaneMachine).toMatchObject({ cores: 2, memoryMiB: 4096 });
    expect(request(small, talos).variables["servicesHost"]).toStrictEqual({
      registry: { enabled: true, sizeGiB: 50 },
      backups: { enabled: true },
    });
    expect(small).toMatchObject({ monitoring: false, logs: { enabled: false }, gitops: { engine: "" } });
    expect(Object.fromEntries(summary(form, talos))["Registry"]).toBe("50 GiB");
  });

  it("takes the stored name and address when made again", () => {
    const form = withServices(newForm(), lost, true);
    expect(form).toMatchObject({
      name: "services",
      namespace: "clusters",
      endpoint: "10.0.0.5",
      servicesHostname: "registry.example.org",
    });
  });

  it("leaves every other cluster as it was", () => {
    expect(request(newForm(), talos).variables).not.toHaveProperty("servicesHost");
  });
});
