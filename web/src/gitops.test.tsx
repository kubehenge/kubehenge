import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { addonMemory, fieldProblems, newForm, request, summary } from "./create-form";
import { applyStaged, fakeServer, type Route } from "./fake-server";
import { GitOpsFields, gitOpsOf, gitOpsProblems, gitOpsVariable, newGitOps, type GitOpsChoice } from "./GitOps";
import { told } from "./live";
import type { Cluster, ClusterClass } from "./types";

const repo = "https://git.example.org/platform/clusters.git";

const ignore = (): void => {
  // The choice is not edited.
};

const choice = (over: Partial<GitOpsChoice>): GitOpsChoice => ({
  ...newGitOps(),
  engine: "argocd",
  url: repo,
  ...over,
});

async function saysWhere(variables: Record<string, unknown>, kubeconfig: boolean): Promise<number> {
  window.history.replaceState(null, "", "/clusters/clusters/web/options");
  fakeServer({
    "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
    "GET /api/clusters/clusters/web": {
      body: {
        ...cluster,
        variables: { gitops: { enabled: true, repository: { url: repo } }, ...variables },
        allowed: { change: true, kubeconfig },
      },
    },
  });
  render(<App />);
  await userEvent.setup({ delay: null }).click(await screen.findByRole("button", { name: "Edit GitOps" }));
  const found = within(screen.getByRole("dialog", { name: "Edit GitOps" })).queryAllByText("Sign in as admin").length;
  cleanup();
  return found;
}

async function sharedOption(cluster?: Cluster): Promise<HTMLElement> {
  fakeServer({ "GET /api/services": { body: { argocd: { offered: true } } } });
  render(<GitOpsFields value={choice({})} onChange={ignore} cluster={cluster} />);
  return screen.findByRole("option", { name: "Argo CD, shared" });
}

describe("the GitOps settings", () => {
  it("offer the shared Argo CD, disabled for a cluster with Applications of its own", async () => {
    await expect(sharedOption()).resolves.toBeEnabled();
    expect(gitOpsVariable(choice({ engine: "shared", hostname: "argo.example.org" }))).not.toHaveProperty("hostname");
    cleanup();
    const own = { ...cluster, gitops: { ownApplications: "it has Applications of its own" } };
    await expect(sharedOption(own)).resolves.toBeDisabled();
    expect(screen.getByText("No shared Argo CD: it has Applications of its own")).toBeInTheDocument();
  });

  it("write the variable the class takes, and read it back", () => {
    const g = choice({ path: "clusters/web", hostname: "argo.example.org", admins: "platform\nPlatform Admins, EU" });
    const v = gitOpsVariable(g);
    expect(v).toStrictEqual({
      enabled: true,
      engine: "argocd",
      repository: { url: repo, revision: "main", path: "clusters/web" },
      auth: "none",
      hostname: "argo.example.org",
      admins: ["platform", "Platform Admins, EU"],
      signIn: { clientSecret: "none" },
    });
    expect(gitOpsOf(v)).toStrictEqual({ ...g, admins: "platform\nPlatform Admins, EU" });
    expect(gitOpsVariable({ ...g, engine: "" }, { enabled: true, repository: { url: repo } })).toStrictEqual({
      enabled: false,
      repository: { url: repo },
    });
    expect(gitOpsVariable({ ...g, engine: "" })).toBeUndefined();
    expect(gitOpsVariable(choice({ engine: "flux", ui: true, admins: "ops" }))).not.toHaveProperty("admins");
  });

  it("hold the repository's URL to the way it is read", () => {
    expect(gitOpsProblems(choice({}))).toStrictEqual({});
    expect(gitOpsProblems(choice({ url: "git@git.example.org:a/b.git" })).url).toMatch(/https:\/\/ or ssh:\/\//u);
    expect(gitOpsProblems(choice({ url: "https://me:t0ken@git.example.org/a.git" })).url).toMatch(
      /token out of the URL/u,
    );
    expect(gitOpsProblems(choice({ auth: "deployKey" })).url).toMatch(/deploy key/u);
    expect(gitOpsProblems(choice({ url: "ssh://git@git.example.org/a.git" })).url).toMatch(/https:\/\//u);
    expect(gitOpsProblems(choice({ path: "../other" })).path).toBeDefined();
    expect(gitOpsProblems(choice({ path: "clusters/my prod" })).path).toBeUndefined();
    expect(gitOpsProblems(choice({ path: "clusters/zürich" })).path).toBeUndefined();
    expect(gitOpsProblems(choice({ revision: "release+hotfix" })).revision).toBeUndefined();
    for (const revision of ["my branch", "a..b", "a~1", ".hidden", "a.lock", "a//b", "a/", "@", "a@{b"]) {
      expect(gitOpsProblems(choice({ revision })).revision).toBeDefined();
    }
    expect(gitOpsProblems(choice({ auth: "existingSecret" })).existingSecret).toBeDefined();
    expect(gitOpsProblems(choice({ engine: "flux", ui: true })).ui).toMatch(/host name and a client secret/u);
    expect(gitOpsProblems(choice({ engine: "flux", ui: true, clientSecret: "stored" })).ui).toBe(
      "Flux's web interface needs a host name",
    );
    expect(
      gitOpsProblems(choice({ engine: "flux", ui: true, hostname: "flux.example.org", clientSecret: "stored" })),
    ).toStrictEqual({});
  });

  it("leave the host keys of a repository read over SSH optional", () => {
    expect(gitOpsProblems(choice({ url: "ssh://git@git.example.org/a.git", auth: "deployKey" }))).toStrictEqual({});
  });

  it("send the repository's certificate authority only for https and only when set", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(gitOpsVariable(choice({}))).toHaveProperty("repository", { url: repo, revision: "main", path: "." });
    expect(gitOpsVariable(choice({ caBundle: `  ${pem}\n\n` }))).toHaveProperty("repository", {
      url: repo,
      revision: "main",
      path: ".",
      caBundle: `${pem}\n`,
    });
    const ssh = "ssh://git@git.example.org/a.git";
    expect(gitOpsVariable(choice({ url: ssh, auth: "deployKey", caBundle: pem }))).toHaveProperty("repository", {
      url: ssh,
      revision: "main",
      path: ".",
    });
    const sent = gitOpsVariable(choice({ caBundle: pem }));
    expect(gitOpsOf(sent).caBundle).toBe(`${pem}\n`);
  });

  it("hold the repository's certificate authority to a PEM certificate", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----";
    expect(gitOpsProblems(choice({ caBundle: pem }))).toStrictEqual({});
    expect(gitOpsProblems(choice({ caBundle: "junk" })).caBundle).toBe("Paste one or more PEM certificates");
    expect(gitOpsProblems(choice({ caBundle: "-----BEGIN PRIVATE KEY-----\nx" })).caBundle).toBe(
      "Paste certificates only, no private key",
    );
    const long = choice({ caBundle: `${pem}\n${"A".repeat(65_536)}` });
    expect(gitOpsProblems(long).caBundle).toBe("At most 64 KiB");
    const secret = { auth: "existingSecret", existingSecret: "s", caBundle: pem } as const;
    expect(gitOpsProblems(choice({ engine: "flux", ...secret }))).toStrictEqual({
      caBundle: "Flux reads ca.crt from your Secret. Add the certificate there",
    });
    expect(gitOpsProblems(choice({ engine: "argocd", ...secret }))).toStrictEqual({});
    const ssh = choice({ url: "ssh://git@git.example.org/a.git", auth: "deployKey", knownHosts: "h k", caBundle: "x" });
    expect(gitOpsProblems(ssh)).toStrictEqual({});
  });

  it("show the certificate authority field for https repositories only", () => {
    const { rerender } = render(<GitOpsFields value={choice({})} onChange={ignore} />);
    expect(screen.getByLabelText("Certificate authority")).toBeInTheDocument();
    const ssh = choice({ url: "ssh://git@git.example.org/a.git", auth: "deployKey" });
    rerender(<GitOpsFields value={ssh} onChange={ignore} />);
    expect(screen.queryByLabelText("Certificate authority")).not.toBeInTheDocument();
  });

  it("give Flux's web interface the stored client secret in place of a public client", async () => {
    const changes: GitOpsChoice[] = [];
    const user = userEvent.setup({ delay: null });
    render(
      <GitOpsFields
        value={choice({ engine: "flux" })}
        onChange={(g) => {
          changes.push(g);
        }}
      />,
    );
    await user.click(screen.getByRole("checkbox", { name: "Serve Flux's web interface" }));
    expect(changes.at(-1)).toMatchObject({ ui: true, clientSecret: "stored" });
  });

  it("go into the wizard's request, summary and memory", () => {
    const cls: ClusterClass = {
      name: "kubehenge-rke2",
      distribution: "rke2",
      annotations: { "kubehenge.dev/addon-memory": '{"argocd":512,"flux":384}' },
      versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+rke2r\d+$` },
      variables: [
        { name: "storage", required: true, schema: { type: "string" } },
        { name: "gitops", required: false, schema: { type: "object" } },
      ],
    };
    const form = { ...newForm(), rancherRegister: false, gitops: choice({ engine: "flux" }) };
    expect(request(form, cls).variables["gitops"]).toMatchObject({ enabled: true, engine: "flux" });
    expect(request({ ...form, gitops: newGitOps() }, cls).variables).not.toHaveProperty("gitops");
    expect(Object.fromEntries(summary(form, cls))).toMatchObject({ GitOps: `Flux from ${repo} (main)` });
    expect(addonMemory(form, cls)).toStrictEqual({ names: ["Flux"], mib: 384, controlPlaneMiB: 0 });
    expect(fieldProblems("Add-ons", { ...form, gitops: choice({ url: "" }) }, cls)).toHaveProperty("gitops.url");
    expect(fieldProblems("Add-ons", { ...form, gitops: choice({ url: "" }) }, { ...cls, variables: [] })).toStrictEqual(
      {},
    );
  });
});

const cluster: Cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-k3s",
  distribution: "k3s",
  version: "v1.36.5+k3s1",
  generation: 1,
  created: new Date().toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: {
    gitops: {
      enabled: true,
      engine: "flux",
      auth: "deployKey",
      repository: { url: "ssh://git@git.example.org/platform/clusters.git", revision: "main", path: "." },
      knownHosts: "git.example.org ssh-ed25519 AAAAC3Nza\n",
    },
  },
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
  gitops: {
    deployKey: "ssh-ed25519 AAAAC3Nza kubehenge clusters/web",
    deployKeyFingerprint: "SHA256:abc",
    deployKeyUrl: "ssh://git@git.example.org/platform/clusters.git",
    hostKeys: ["ssh-ed25519 SHA256:def"],
  },
};

const newKey = {
  deployKey: "ssh-ed25519 AAAAC3Nza kubehenge clusters/web",
  deployKeyFingerprint: "SHA256:abc",
};

const offer = (key: string): Route => ({ body: { ...cluster, gitops: { ...cluster.gitops, newHostKeys: [key] } } });

describe("a cluster's GitOps options", () => {
  it("replace the deploy key and show it waiting for the forge, or why not", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const replaced = { deployKey: "ssh-ed25519 AAAANEW kubehenge clusters/web", deployKeyFingerprint: "SHA256:new" };
    const rotate = "POST /api/clusters/clusters/web/gitops/rotate-key";
    const routes: Record<string, Route> = {
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: cluster },
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "accepted" } },
      [rotate]: () => {
        routes[rotate] = { body: { ...replaced, state: "waiting" } };
        return { status: 409, body: { error: "the cluster has no deploy key yet" } };
      },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    await expect(within(dialog).findByText("Accepted")).resolves.toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "New key" }));
    await user.click(within(dialog).getByRole("button", { name: "Replace key" }));
    await expect(within(dialog).findByText(/no deploy key yet/u)).resolves.toBeInTheDocument();
    expect(within(dialog).getByLabelText("Deploy key")).toHaveTextContent("AAAAC3Nza");

    await user.click(within(dialog).getByRole("button", { name: "New key" }));
    await user.click(within(dialog).getByRole("button", { name: "Replace key" }));
    await expect(within(dialog).findByText("Waiting for the forge")).resolves.toBeInTheDocument();
    expect(within(dialog).getByLabelText("Deploy key")).toHaveTextContent("AAAANEW");
    expect(calls.filter((c) => c.key === "POST /api/clusters/clusters/web/gitops/rotate-key")).toHaveLength(2);
  });

  it("say nothing has changed after GitOps is switched on and off again", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: { ...cluster, gitops: undefined, variables: {} } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("switch", { name: "GitOps" }));
    const dialog = within(screen.getByRole("dialog", { name: "Edit GitOps" }));
    await user.selectOptions(dialog.getByLabelText("GitOps"), "");
    expect(dialog.getByText("Nothing has changed yet.")).toBeInTheDocument();
    expect(dialog.queryByText("Fix what is marked above.")).not.toBeInTheDocument();
  });

  it("trust a host's new key", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const trust = "POST /api/clusters/clusters/web/gitops/trust-host-key";
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": {
        body: { ...cluster, gitops: { ...cluster.gitops, newHostKeys: ["ssh-ed25519 SHA256:ghi"] } },
      },
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "accepted" } },
      [trust]: { status: 204 },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    expect(screen.getByText("Host key changed", { selector: ".option-hint" })).toBeInTheDocument();
    expect(within(dialog).getByRole("list", { name: "Old host keys" })).toBeInTheDocument();
    expect(within(dialog).getByRole("list", { name: "New host keys" })).toHaveTextContent("ssh-ed25519 SHA256:ghi");
    await user.click(within(dialog).getByRole("button", { name: "Trust new key" }));
    await expect(within(dialog).findByText("New key trusted")).resolves.toBeInTheDocument();
    expect(calls.filter((c) => c.key === trust).map((c) => c.body)).toStrictEqual([
      { fingerprints: ["ssh-ed25519 SHA256:ghi"] },
    ]);
  });

  it("offer a second new key after one was trusted", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const read = "GET /api/clusters/clusters/web";
    const routes: Record<string, Route> = {
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [read]: offer("ssh-ed25519 SHA256:ghi"),
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "accepted" } },
      "POST /api/clusters/clusters/web/gitops/trust-host-key": { status: 204 },
    };
    fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    await user.click(within(dialog).getByRole("button", { name: "Trust new key" }));
    await expect(within(dialog).findByText("New key trusted")).resolves.toBeInTheDocument();

    routes[read] = offer("ssh-ed25519 SHA256:jkl");
    act(() => told());
    await expect(within(dialog).findByText("ssh-ed25519 SHA256:jkl")).resolves.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Trust new key" })).toBeEnabled();
  });

  it("say when the offered host key has changed and show the current one", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const read = "GET /api/clusters/clusters/web";
    const trust = "POST /api/clusters/clusters/web/gitops/trust-host-key";
    const routes: Record<string, Route> = {
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      [read]: offer("ssh-ed25519 SHA256:ghi"),
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "accepted" } },
      [trust]: () => {
        routes[read] = offer("ssh-ed25519 SHA256:jkl");
        return { status: 409, body: { error: "the host's new key changed or is gone. Check it again" } };
      },
    };
    fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    await user.click(within(dialog).getByRole("button", { name: "Trust new key" }));
    await expect(within(dialog).findByText(/changed or is gone/u)).resolves.toBeInTheDocument();
    await expect(within(dialog).findByText("ssh-ed25519 SHA256:jkl")).resolves.toBeInTheDocument();
  });

  it("show the deploy key to copy and save a change", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: cluster },
      "PATCH /api/clusters/clusters/web": { body: cluster },
      "GET /api/clusters/clusters/web/credentials/gitops": { body: { purpose: "gitops", set: false, canChange: true } },
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "accepted" } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await expect(
      screen.findByRole("cell", {
        name: /Flux from ssh:\/\/git@git\.example\.org\/platform\/clusters\.git \(main\)/u,
      }),
    ).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    expect(within(dialog).getByLabelText("Deploy key")).toHaveTextContent(
      "ssh-ed25519 AAAAC3Nza kubehenge clusters/web",
    );
    expect(within(dialog).getByText("ssh-ed25519 SHA256:def")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Copy deploy key" }));
    await expect(navigator.clipboard.readText()).resolves.toBe("ssh-ed25519 AAAAC3Nza kubehenge clusters/web");
    await expect(within(dialog).findByRole("button", { name: "Copied" })).resolves.toBeInTheDocument();

    const save = within(dialog).getByRole("button", { name: "Add to plan" });
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.clear(within(dialog).getByLabelText("Path"));
    await user.type(within(dialog).getByLabelText("Path"), "clusters/web");
    await user.selectOptions(within(dialog).getByLabelText("Access"), "token");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await expect(within(dialog).findByRole("group", { name: "Repository token" })).resolves.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("Access"), "deployKey");
    await user.click(save);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await applyStaged(user);
    expect(calls.find((c) => c.key === "PATCH /api/clusters/clusters/web")?.body).toStrictEqual({
      variables: {
        gitops: {
          enabled: true,
          engine: "flux",
          auth: "deployKey",
          repository: {
            url: "ssh://git@git.example.org/platform/clusters.git",
            revision: "main",
            path: "clusters/web",
          },
          knownHosts: "git.example.org ssh-ed25519 AAAAC3Nza\n",
          signIn: { clientSecret: "none" },
        },
      },
    });
  });

  it("hide the deploy key once another repository URL is typed", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: cluster },
      "GET /api/clusters/clusters/web/credentials/gitops": { body: { purpose: "gitops", set: false, canChange: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    expect(within(dialog).getByLabelText("Deploy key")).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText("URL"));
    await user.type(within(dialog).getByLabelText("URL"), "ssh://git@git.example.org/other.git");
    expect(within(dialog).queryByLabelText("Deploy key")).not.toBeInTheDocument();
    expect(within(dialog).getByText("Deploy key shown here once saved")).toBeInTheDocument();
  });

  it("say where Argo CD's admin password is, without a provider and to kubeconfig holders only", async () => {
    await expect(saysWhere({}, true)).resolves.toBe(1);
    await expect(saysWhere({}, false)).resolves.toBe(0);
    await expect(
      saysWhere({ oidc: [{ issuerURL: "https://id.example.org", clientID: "kubernetes" }] }, true),
    ).resolves.toBe(0);
  });

  it("let only those who may take the kubeconfig choose a repository", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: { ...cluster, allowed: { change: true, kubeconfig: false } } },
      "GET /api/clusters/clusters/web/gitops/key": { body: { ...newKey, state: "waiting" } },
      "PATCH /api/clusters/clusters/web": { body: cluster },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: "Edit GitOps" }));
    const dialog = screen.getByRole("dialog", { name: "Edit GitOps" });
    expect(within(dialog).getByLabelText("URL")).toBeDisabled();
    expect(within(dialog).getByRole("option", { name: "Argo CD (recommended)" })).toBeDisabled();
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(dialog).getByText(/needs Sys.Modify/u)).toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("GitOps"), "");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await applyStaged(user);
    expect(calls.find((c) => c.key === "PATCH /api/clusters/clusters/web")?.body).toMatchObject({
      variables: { gitops: { enabled: false, engine: "flux" } },
    });
  });
});
