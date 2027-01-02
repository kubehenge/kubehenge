import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { namespaceProblem, newRestoreFields, restoreProblems, restoreRequest, restoreScope } from "./backup-runs";
import {
  backupFieldsOf,
  backupProblems,
  backupsText,
  backupsVariable,
  chooseTarget,
  dailyTime,
  needsKey,
  scheduleProblem,
  scheduleText,
  withTarget,
} from "./Backups";
import { fieldProblems, newForm, pendingCredentials, request, summary, withBackupChoices } from "./create-form";
import { applyStaged, fakeServer, held, type Route } from "./fake-server";
import type { ClusterBackups, ClusterClass, RestoreRun } from "./types";
import { browserZone, dateTime } from "./ui";

const targets = JSON.stringify([
  { name: "store", endpoint: "https://s3.example.org:8333", bucket: "backups", checksums: true },
  { name: "aws", bucket: "aws-backups", region: "eu-central-2", checksums: true },
]);

const k3s: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+k3s\d+$` },
  annotations: { "kubehenge.dev/backup-targets": targets, "kubehenge.dev/addon-memory": '{"backups":384}' },
  variables: [{ name: "backups", required: false, schema: { type: "object" } }],
};

const offered = (prefix: string) => [
  { name: "store", bucket: "backups", endpoint: "https://s3.example.org" },
  { name: "nas", bucket: "backups", endpoint: "https://S3.example.org/", prefix },
];

describe("two backup targets", () => {
  const chosen = backupFieldsOf({ enabled: true, target: "store", secondTarget: "nas" });

  it("refuses the first one's bucket under another name, not another prefix", () => {
    expect(backupProblems(chosen, offered("")).secondTarget).toBe("Same bucket as the first target");
    expect(backupProblems(chosen, offered("copy")).secondTarget).toBeUndefined();
  });
});

const cluster = {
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
  variables: { backups: { enabled: false } },
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const backingUp = {
  ...cluster,
  variables: {
    backups: { enabled: true, target: "store", schedule: "30 1 * * 1,4", timeZone: "UTC", retentionDays: 14 },
  },
};

const started = "2026-10-21T01:30:00Z";

const view: ClusterBackups = {
  enabled: true,
  target: "store",
  reachable: true,
  location: "Available",
  lastBackup: started,
  backups: [
    {
      name: "kubehenge-abcde",
      phase: "InProgress",
      scheduled: false,
      by: "dev@pve",
      items: 3,
      total: 40,
      warnings: 0,
      errors: 0,
    },
    {
      name: "velero-scheduled-20261021013000",
      phase: "Completed",
      scheduled: true,
      started,
      expires: "2026-11-04T01:30:00Z",
      items: 40,
      total: 40,
      warnings: 2,
      errors: 0,
    },
  ],
  restores: [
    {
      name: "velero-scheduled-20261021013000-x",
      backup: "velero-scheduled-20261021013000",
      phase: "InProgress",
      by: "dev@pve",
      namespaces: ["shop"],
      volumeData: true,
      started,
      items: 10,
      total: 20,
      warnings: 0,
      errors: 0,
      volumes: 2,
      volumesDone: 1,
      bytesDone: 1024,
      bytesTotal: 4096,
    },
  ],
  sources: [],
  attention: [],
  canBackUp: true,
  canDelete: true,
  canRestore: true,
};

const scheduledBackup = "velero-scheduled-20261021013000";
const scheduledTitle = `${dateTime("2026-10-21T01:30:00Z")} backup`;

const finishedRestore: RestoreRun = {
  name: "shop-restore",
  backup: scheduledBackup,
  phase: "PartiallyFailed",
  by: "dev@pve",
  namespaces: ["shop"],
  excludedResources: ["pods"],
  volumeData: false,
  started,
  completed: started,
  items: 20,
  total: 20,
  warnings: 1,
  errors: 2,
  volumes: 0,
  volumesDone: 0,
  bytesDone: 0,
  bytesTotal: 0,
};

const dr = {
  ...backingUp,
  name: "dr",
  pool: "/pool/kubehenge/clusters.dr",
  variables: { backups: { ...backingUp.variables.backups, readFrom: ["web"] } },
};

const signedIn = { "GET /api/session": { body: { user: "dev@pve", csrf: "c", canTrust: true } } };

describe("backup schedules", () => {
  it("say in words when they run", () => {
    expect(scheduleText("0 2 * * *")).toBe("Every day at 02:00");
    expect(scheduleText("30 1 * * 1,4")).toBe("Every Monday, Thursday at 01:30");
    expect(scheduleText("15 * * * *")).toBe("Every hour at minute 15");
    expect(scheduleText("@weekly")).toBe("Every Sunday at 00:00");
    expect(scheduleText("0 2 1 * *")).toBe("Cron 0 2 1 * *");
    expect(backupsText({ enabled: true, target: "store", timeZone: "Europe/Zurich" })).toBe(
      "Every day at 02:00 (Europe/Zurich), kept 7 days, to store",
    );
    expect(backupsText({ enabled: false })).toBe("Off");
  });

  it("refuse what cron would", () => {
    expect(scheduleProblem("0 2 * * *")).toBeUndefined();
    expect(scheduleProblem("@daily")).toBeUndefined();
    expect(scheduleProblem("")).toMatch(/Enter a schedule/u);
    expect(scheduleProblem("0 2 * *")).toMatch(/Enter 5 fields/u);
    expect(scheduleProblem("CRON_TZ=UTC 0 2 * * *")).toMatch(/time zone/u);
    expect(scheduleProblem("{{ .Values }} * * * *")).toMatch(/Enter 5 fields/u);
    expect(namespaceProblem([])).toMatch(/at least one/u);
    expect(namespaceProblem(["Shop"])).toMatch(/not a namespace/u);
    expect(namespaceProblem(["shop", "shop"])).toMatch(/twice/u);
    expect(namespaceProblem(["shop", "web"])).toBeUndefined();
  });
});

describe("a new cluster's backups", () => {
  it("go into the request with the target its class offers", () => {
    const form = withBackupChoices({ ...newForm(), name: "web", backups: true }, k3s, true);
    expect(form.backupFields.target).toBe("store");
    expect(fieldProblems("Add-ons", form, k3s)).toStrictEqual({});
    const chosen = withBackupChoices(
      {
        ...form,
        backupFields: { ...form.backupFields, target: "aws", retention: "30" },
        backupKey: { accessKeyID: "AKIA", secretAccessKey: "secret" },
      },
      k3s,
      true,
    );
    expect(fieldProblems("Add-ons", chosen, k3s)).toStrictEqual({});
    expect(request(chosen, k3s).variables["backups"]).toStrictEqual({
      enabled: true,
      target: "aws",
      schedule: "0 2 * * *",
      timeZone: browserZone(),
      retentionDays: 30,
      volumes: "all",
    });
    expect(JSON.stringify(request(chosen, k3s).variables)).not.toContain("secret");
    expect(request(chosen, k3s).backupKey).toStrictEqual({ accessKeyID: "AKIA", secretAccessKey: "secret" });
    expect(Object.fromEntries(summary(chosen, k3s))["Backups"]).toMatch(/kept 30 days, to aws, own access key/u);
    const waiting = withBackupChoices({ ...chosen, backupKey: {} }, k3s, false);
    expect(waiting).toMatchObject({ storeBackupKey: false });
    expect(fieldProblems("Add-ons", waiting, k3s)).toStrictEqual({});
    expect(pendingCredentials(waiting, k3s)).toStrictEqual([]);
    expect(Object.fromEntries(summary(waiting, k3s))["Backups"]).toMatch(/waits for the cluster's access key/u);
  });
});

describe("a cluster's backups", () => {
  it("are switched on in its options, with the key stored apart", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    const calls = fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: cluster },
      "GET /api/classes": { body: [k3s] },
      "GET /api/clusters/clusters/web/credentials/backup": { body: { purpose: "backup", set: true, canChange: true } },
      "PATCH /api/clusters/clusters/web": { body: backingUp },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("switch", { name: "Backups" }));
    const dialog = screen.getByRole("dialog", { name: "Set up backups" });
    expect(within(dialog).getByText("Choose a target")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Add to plan" })).toHaveAttribute("aria-disabled", "true");
    await user.selectOptions(within(dialog).getByLabelText("Target"), "store");
    expect(within(dialog).getByLabelText("Schedule")).toHaveValue("daily");
    expect(within(dialog).getByLabelText("Time")).toHaveValue("02:00");
    expect(within(dialog).queryByLabelText("Cron schedule")).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("Schedule"), "Custom");
    const schedule = within(dialog).getByLabelText("Cron schedule");
    expect(schedule).toHaveAccessibleDescription(/Every day at 02:00/u);
    await user.clear(schedule);
    await user.type(schedule, "0 3 * * 0");
    expect(schedule).toHaveAccessibleDescription(/Every Sunday at 03:00/u);
    const zone = within(dialog).getByLabelText("Time zone");
    await user.clear(zone);
    await user.type(zone, "Nowhere");
    expect(within(dialog).getByText("Choose a time zone from the list")).toBeInTheDocument();
    await user.clear(zone);
    await user.type(zone, "UTC");
    await user.click(within(dialog).getByRole("button", { name: "Add to plan" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await applyStaged(user);
    expect(calls.findLast((c) => c.key === "PATCH /api/clusters/clusters/web")?.body).toStrictEqual({
      variables: {
        backups: {
          enabled: true,
          target: "store",
          schedule: "0 3 * * 0",
          timeZone: "UTC",
          retentionDays: 7,
          volumes: "all",
        },
      },
    });
  });

  it("cannot be planned while no access key is stored", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/options");
    fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: cluster },
      "GET /api/classes": { body: [k3s] },
      "GET /api/clusters/clusters/web/credentials/backup": { body: { purpose: "backup", set: false, canChange: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("switch", { name: "Backups" }));
    const dialog = screen.getByRole("dialog", { name: "Set up backups" });
    await user.selectOptions(within(dialog).getByLabelText("Target"), "store");
    const add = within(dialog).getByRole("button", { name: "Add to plan" });
    await waitFor(() => expect(add).toHaveAttribute("data-reason", "Store the access key first"));
    expect(add).toHaveAttribute("aria-disabled", "true");
    expect(within(dialog).getByText("Store the access key first")).toBeVisible();
  });

  it("keep a backup in neither of the two targets on the page, as an earlier one", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const [, done] = view.backups;
    fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": {
        body: {
          ...view,
          secondTarget: "aws",
          backups: [
            { ...done, target: "store" },
            { ...done, name: "kubehenge-before", target: "nas" },
          ],
        },
      },
    });
    render(<App />);

    const heading = await screen.findByRole("heading", { name: "Earlier backups" });
    expect(heading.nextElementSibling?.nextElementSibling?.querySelectorAll("tbody tr")).toHaveLength(1);
  });

  it("are listed, made at once and restored", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const calls = fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": { body: view },
      "POST /api/clusters/clusters/web/backups": { status: 201, body: view.backups[0] },
      "POST /api/clusters/clusters/web/restores": { status: 201, body: view.restores[0] },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await expect(
      screen.findByText("Every Monday, Thursday at 01:30 (UTC), kept 14 days, to store"),
    ).resolves.toBeInTheDocument();
    expect(screen.getByText("Reachable")).toBeInTheDocument();
    const scheduled = screen.getByRole("row", { name: / backup .*By the schedule/u });
    expect(scheduled).toHaveTextContent("By the schedule");
    expect(scheduled).toHaveTextContent("2 warnings.");
    expect(screen.getByRole("button", { name: "Restore kubehenge-abcde" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("1 of 2 volumes, 1.0 KiB of 4.0 KiB")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Back up now" }));
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("POST /api/clusters/clusters/web/backups"));

    await user.click(screen.getByRole("button", { name: `Restore ${scheduledTitle}` }));
    const dialog = screen.getByRole("dialog", { name: `Restore ${scheduledTitle}` });
    await user.click(within(dialog).getByLabelText("Only some namespaces"));
    await user.click(within(dialog).getByRole("button", { name: "Restore" }));
    expect(within(dialog).getByText("Enter at least one namespace")).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText("Namespaces"), "shop, web");
    await user.click(within(dialog).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === "POST /api/clusters/clusters/web/restores")?.body).toStrictEqual({
      backup: "velero-scheduled-20261021013000",
      namespaces: ["shop", "web"],
    });
  });

  it.each([
    { state: "loading", classes: held().route, own: undefined, shown: "" },
    { state: "failed", classes: { status: 500 }, own: undefined, shown: " (zone not read)" },
    { state: "loading", classes: held().route, own: "Asia/Tokyo", shown: " (Asia/Tokyo)" },
    { state: "failed", classes: { status: 500 }, own: "Asia/Tokyo", shown: " (Asia/Tokyo)" },
  ])("name the zone only as far as it is known: classes $state, own zone $own", async ({ classes, own, shown }) => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const backups = { enabled: true, target: "store", schedule: "30 1 * * 1,4", retentionDays: 14, timeZone: own };
    fakeServer({
      ...signedIn,
      "GET /api/classes": classes,
      "GET /api/clusters/clusters/web": { body: { ...cluster, variables: { backups } } },
      "GET /api/clusters/clusters/web/backups": { body: view },
    });
    render(<App />);

    await expect(
      screen.findByText(`Every Monday, Thursday at 01:30${shown}, kept 14 days, to store`),
    ).resolves.toBeInTheDocument();
  });

  it("name the zone of the last scheduled backup where the schedule runs in another", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const backups = { ...backingUp.variables.backups, timeZone: "Asia/Tokyo" };
    fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: { ...cluster, variables: { backups } } },
      "GET /api/clusters/clusters/web/backups": { body: view },
    });
    render(<App />);

    const last = await screen.findByText("Last scheduled backup");
    expect(last.nextElementSibling).toHaveTextContent(`${dateTime(started, "Asia/Tokyo")} Asia/Tokyo (`);
  });

  it("say what restoring needs of those who may not", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": {
        body: { ...view, canRestore: false, reachable: false, message: "Setting up Velero." },
      },
    });
    render(<App />);
    await expect(
      screen.findByText(/Restoring needs Sys.Modify on pool kubehenge\/clusters.web/u),
    ).resolves.toBeInTheDocument();
    expect(screen.getByText("Setting up Velero.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back up now" })).toHaveAttribute("aria-disabled", "true");
  });

  it("are deleted once confirmed", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const deletion = `DELETE /api/clusters/clusters/web/backups/${scheduledBackup}`;
    const calls = fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": { body: view },
      [deletion]: { status: 202, body: { ...view.backups[1], deleting: true } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    const remove = await screen.findByRole("button", { name: `Delete ${scheduledTitle}` });
    expect(screen.getByRole("button", { name: "Delete kubehenge-abcde" })).toHaveAttribute("aria-disabled", "true");
    await user.click(remove);
    const dialog = screen.getByRole("dialog", { name: `Delete ${scheduledTitle}` });
    await user.click(within(dialog).getByRole("button", { name: "Delete backup" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === deletion)?.body).toStrictEqual({ confirm: scheduledBackup });
  });

  it("show other clusters' backups, what needs a look and what a restore left", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const [, scheduled] = view.backups;
    fakeServer({
      ...signedIn,
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": {
        body: {
          ...view,
          backups: [
            ...view.backups.slice(0, 1),
            { ...scheduled, deleting: true, deleteErrors: ["the target refused"] },
            { ...scheduled, name: "shop-20261020", from: "shop" },
            {
              ...scheduled,
              name: "typo",
              phase: "FailedValidation",
              refused: ["no namespace shpo", "no such location"],
            },
          ],
          sources: [{ cluster: "shop", phase: "Available", volumeData: false }],
          restores: [finishedRestore],
          attention: [
            {
              severity: "warning",
              section: "backups",
              what: "Backups overdue",
              message: "None has completed since 2026-10-21 01:30 UTC.",
            },
          ],
        },
      },
      "GET /api/clusters/clusters/web/restores/shop-restore/results": {
        body: {
          errors: {
            velero: [],
            cluster: ["no kind Widget in the cluster"],
            namespaces: [{ namespace: "shop", messages: ["persistentvolumeclaims data already exists"] }],
            more: 3,
          },
          warnings: { velero: [], cluster: [], namespaces: [] },
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await expect(
      screen.findByText("Backups overdue. None has completed since 2026-10-21 01:30 UTC."),
    ).resolves.toBeInTheDocument();
    expect(screen.getByText("their resources only, not their volumes' data")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Backups of shop" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Restore shop-20261020" })).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Delete shop-20261020" })).not.toBeInTheDocument();
    const deleting = screen.getByRole("row", { name: / backup .*By the schedule.*Deleting/u });
    expect(deleting).toHaveTextContent("Deleting");
    expect(deleting).toHaveTextContent("Not deleted: the target refused.");
    expect(screen.getByRole("row", { name: /typo/u })).toHaveTextContent("No namespace shpo.No such location.");
    expect(within(deleting).getByRole("button", { name: `Delete ${scheduledTitle}` })).toHaveAttribute(
      "aria-disabled",
      "true",
    );

    const restore = screen.getByRole("row", { name: new RegExp(`^${scheduledTitle} shop`, "u") });
    expect(restore).toHaveTextContent("shop; without volume data");
    expect(restore).toHaveTextContent("2 errors, 1 warning.");
    await user.click(within(restore).getByRole("button", { name: "Results of shop-restore" }));
    const dialog = screen.getByRole("dialog", { name: "Results of shop-restore" });
    await expect(within(dialog).findByText("no kind Widget in the cluster")).resolves.toBeInTheDocument();
    expect(
      within(dialog).getByRole("row", { name: "shop persistentvolumeclaims data already exists" }),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("3 more are not shown.")).toBeInTheDocument();
    expect(within(dialog).getByText("None.")).toBeInTheDocument();
  });

  it("are restored into a cluster that reads them, without the data it cannot read", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const [, scheduled] = view.backups;
    const calls = fakeServer({
      ...signedIn,
      "GET /api/clusters": { body: [backingUp, dr] },
      "GET /api/clusters/clusters/web": { body: backingUp },
      "GET /api/clusters/clusters/web/backups": { body: view },
      "GET /api/clusters/clusters/dr/backups": {
        body: {
          ...view,
          backups: [{ ...scheduled, from: "web" }],
          restores: [],
          sources: [{ cluster: "web", phase: "Available", volumeData: false }],
        },
      },
      "POST /api/clusters/clusters/dr/restores": { status: 201, body: { ...finishedRestore, phase: "New" } },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await expect(screen.findByText("Read by")).resolves.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: `Restore ${scheduledTitle}` }));
    const dialog = screen.getByRole("dialog", { name: `Restore ${scheduledTitle}` });
    const data = within(dialog).getByLabelText("Restore the volumes' data");
    expect(data).toBeChecked();
    await user.selectOptions(within(dialog).getByLabelText("Into"), "dr");
    await waitFor(() => expect(data).toBeDisabled());
    expect(data).not.toBeChecked();
    expect(data).toHaveAccessibleDescription(/cannot read this backup's volume data/u);

    await user.click(within(dialog).getByText("Limit by type"));
    const only = within(dialog).getByRole("group", { name: "Only these types" });
    await user.click(within(only).getByLabelText("deployments"));
    expect(within(only).getByLabelText("deployments")).toBeChecked();
    await user.click(within(only).getByLabelText("deployments"));
    await user.type(within(dialog).getByLabelText("Skip namespaces"), "logs");
    await user.click(within(dialog).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === "POST /api/clusters/clusters/dr/restores")?.body).toStrictEqual({
      backup: scheduledBackup,
      excludedNamespaces: ["logs"],
      volumeData: false,
    });
    expect(screen.getByRole("link", { name: "Open it" })).toHaveAttribute("href", "/clusters/clusters/dr/backups");
  });
});

describe("a restore's choices", () => {
  it("go to the server as it takes them", () => {
    const f = newRestoreFields();
    expect(restoreProblems(f)).toStrictEqual({});
    expect(restoreRequest("b", f)).toStrictEqual({ backup: "b" });
    expect(restoreProblems({ ...f, whole: false })).toStrictEqual({ namespaces: "Enter at least one namespace" });
    expect(restoreProblems({ ...f, resources: "Deployments" })).toStrictEqual({
      resources: "Deployments is not a kind name",
    });
    expect(restoreProblems({ ...f, resources: "deployments, secrets", excludedResources: "secrets" })).toStrictEqual({
      excludedResources: "A kind is both restored and left out",
    });
    expect(
      restoreRequest("b", {
        ...f,
        excludedNamespaces: "kube-public, logs",
        resources: "deployments",
        excludedResources: "secrets",
        volumeData: false,
      }),
    ).toStrictEqual({
      backup: "b",
      excludedNamespaces: ["kube-public", "logs"],
      resources: ["deployments"],
      excludedResources: ["secrets"],
      volumeData: false,
    });
    expect(restoreRequest("b", { ...f, whole: false, namespaces: "shop", excludedNamespaces: "logs" })).toStrictEqual({
      backup: "b",
      namespaces: ["shop"],
    });
    expect(restoreScope(finishedRestore)).toBe("shop; without volume data");
    expect(
      restoreScope({
        ...finishedRestore,
        namespaces: [],
        excludedNamespaces: ["logs"],
        resources: ["deployments"],
        excludedResources: ["secrets"],
        volumeData: true,
      }),
    ).toBe("Every namespace but logs; only deployments; without secrets");
  });
});

describe("a daily backup's time", () => {
  it("is read from a cron line that runs once a day", () => {
    expect(dailyTime("0 2 * * *")).toBe("02:00");
    expect(dailyTime("30 14 * * *")).toBe("14:30");
    expect(dailyTime("0 */12 * * *")).toBeUndefined();
    expect(dailyTime("0 2 * * 0")).toBeUndefined();
    expect(dailyTime("61 2 * * *")).toBeUndefined();
    expect(dailyTime("0 24 * * *")).toBeUndefined();
  });
});

describe("a restore", () => {
  const routes = {
    "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
    "GET /api/clusters/clusters/web": { body: backingUp },
    "GET /api/clusters/clusters/web/backups": { body: view },
    [`GET /api/clusters/clusters/web/backups/${scheduledBackup}/namespaces`]: { body: { present: ["shop", "web"] } },
    "POST /api/clusters/clusters/web/restores": { status: 201, body: view.restores[0] },
  };

  it("offers the namespaces in the cluster now, and says the backup may not hold them", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: `Restore ${scheduledTitle}` }));
    const dialog = screen.getByRole("dialog", { name: `Restore ${scheduledTitle}` });
    expect(within(dialog).getByText("40 items in the backup")).toBeInTheDocument();
    await user.click(within(dialog).getByLabelText("Only some namespaces"));
    await user.click(await within(dialog).findByLabelText("shop"));
    expect(within(dialog).getByRole("group", { name: "In web now" })).toHaveTextContent(
      "The backup may not hold all of these",
    );
    await user.click(within(dialog).getByRole("button", { name: "Restore" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === "POST /api/clusters/clusters/web/restores")?.body).toStrictEqual({
      backup: scheduledBackup,
      namespaces: ["shop"],
    });
  });

  it("offers every namespace the backup holds, with its volumes' size", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups");
    fakeServer({
      ...routes,
      [`GET /api/clusters/clusters/web/backups/${scheduledBackup}/namespaces`]: {
        body: { present: ["web"], held: ["gone", "web"], size: 2048 },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);

    await user.click(await screen.findByRole("button", { name: `Restore ${scheduledTitle}` }));
    const dialog = await screen.findByRole("dialog", { name: `Restore ${scheduledTitle}, 2.0 KiB of volumes` });
    await user.click(within(dialog).getByLabelText("Only some namespaces"));
    const listed = within(dialog).getByRole("group", { name: "In the backup" });
    expect(within(listed).getByLabelText("gone")).toBeInTheDocument();
    expect(listed).not.toHaveTextContent("may not hold");
  });

  it("asked for by the address opens on the newest backup that can be restored", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups?restore=newest");
    fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<App />);

    const dialog = await screen.findByRole("dialog", { name: `Restore ${scheduledTitle}` });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(window.location.search).toBe("");
  });

  it("keeps the backup it opened on while a newer one finishes and restore is blocked", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web/backups?restore=newest");
    const served: Record<string, Route> = { ...routes };
    fakeServer(served);
    render(<App />);
    const name = `Restore ${scheduledTitle}`;
    await screen.findByRole("dialog", { name });

    const newer = { ...view.backups[1], name: "kubehenge-newer" };
    served["GET /api/clusters/clusters/web/backups"] = {
      body: { ...view, canRestore: false, backups: [newer, ...view.backups] },
    };
    document.dispatchEvent(new Event("visibilitychange"));

    await screen.findByRole("button", { name: "Restore kubehenge-newer", hidden: true });
    expect(screen.getByRole("dialog", { name })).toBeInTheDocument();
  });
});

describe("a schedule that names no zone", () => {
  it("is said in the site's zone", () => {
    expect(backupsText({ enabled: true, target: "store" }, "Europe/Zurich")).toContain("(Europe/Zurich)");
  });
});

const withStore = [
  { name: "services", bucket: "backups", endpoint: "https://192.0.2.9:32381" },
  { name: "aws", bucket: "aws-backups" },
];

describe("the services cluster's backup store", () => {
  const fields = backupFieldsOf({ enabled: false });

  it("leaves the outside target the default", () => {
    expect(withTarget(fields, withStore).target).toBe("aws");
  });

  it("copies to the one outside target, and says none where that is switched off", () => {
    const chosen = chooseTarget(fields, "services", withStore);
    expect(chosen.secondTarget).toBe("aws");
    expect(backupsVariable({ ...chosen, secondTarget: "" }).secondTarget).toBe("");
  });

  it("is the default alone, with no key to type", () => {
    const only = withTarget(fields, withStore.slice(0, 1));
    expect([only.target, needsKey(only)]).toStrictEqual(["services", false]);
  });
});
