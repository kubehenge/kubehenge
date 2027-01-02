import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { DashboardOpen } from "./DashboardOpen";
import { fakeServer } from "./fake-server";
import { DashboardLink, PluginChoices } from "./PluginSettings";
import { web } from "./readstates-fixtures";

const command = "kubectl -n e2e-web port-forward svc/web 8080:80";

const dashboard = {
  name: "e2e.web",
  title: "Web dashboard",
  state: "Up to date",
  tone: "ok",
  clusters: [],
  actions: [],
  outside: true,
  addon: true,
  dashboard: command,
};

const plugins = { "GET /api/plugins": { body: { plugins: [dashboard] } } };

const chosen = { ...web, variables: { plugins: { "e2e.web": {} } } };

describe("a dashboard plugin", () => {
  it("gets a button on the cluster that chose it", async () => {
    fakeServer(plugins);
    render(<DashboardLink cluster={chosen} />);
    const link = await screen.findByRole("link", { name: "Open dashboard" });
    expect(link).toHaveAttribute("href", `/clusters/${web.namespace}/${web.name}/dashboard`);
    expect(link).toHaveAttribute("target", "_blank");
  });

  it("is chosen in one place, not as a further add-on", async () => {
    const calls = fakeServer(plugins);
    render(<PluginChoices chosen={{}} onChange={vi.fn<() => void>()} />);
    await waitFor(() => expect(calls.length).toBeGreaterThan(0));
    expect(screen.queryByRole("checkbox", { name: "Install Web dashboard" })).not.toBeInTheDocument();
  });

  it("shows the command where no port can be opened", async () => {
    const path = `/api/clusters/${web.namespace}/${web.name}/dashboard`;
    fakeServer({ [`POST ${path}`]: { body: { command } } });
    render(<DashboardOpen namespace={web.namespace} name={web.name} />);
    await expect(screen.findByText(command)).resolves.toBeInTheDocument();
    expect(screen.getByText("Then open http://localhost:8080")).toBeInTheDocument();
  });

  it("switches Headlamp off when saved on a cluster's options", async () => {
    const path = "/api/clusters/clusters/web";
    const held = {
      ...web,
      namespace: "clusters",
      name: "web",
      variables: { headlamp: { enabled: true } },
    };
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      ...plugins,
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [`GET ${path}`]: { body: held },
      [`PATCH ${path}`]: { body: held },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("switch", { name: "Web dashboard" }));
    const dialog = screen.getByRole("dialog", { name: "Web dashboard" });
    await expect(within(dialog).findByText("Switches Headlamp off")).resolves.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: /^(?:Save|Review)/u }));
    await waitFor(() =>
      expect(calls.map((c) => JSON.stringify(c.body)).join("\n")).toContain(
        '"plugins":{"e2e.web":{"settings":{}}},"headlamp":{"enabled":false}',
      ),
    );
  });
});
