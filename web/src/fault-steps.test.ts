import { describe, expect, it } from "vitest";

import { caFix, faultStep, withoutInstall } from "./fault-steps";
import type { Attention, UnwellPod } from "./types";

const c = { namespace: "default", name: "web" };
const fault = (what: string, message = ""): Attention => ({ severity: "warning", section: "nodes", what, message });
const basePod: UnwellPod = {
  namespace: "shop",
  name: "api",
  severity: "error",
  reason: "",
  restarts: 0,
  containers: [],
};
const pod = (reason: string): UnwellPod => ({ ...basePod, reason });

describe("a fault's step", () => {
  it("gives a pod that exits its last log and any other pod its description", () => {
    expect(faultStep(c, fault("Pod"), pod("CrashLoopBackOff"))?.command).toBe("kubectl logs -n shop api --previous");
    expect(faultStep(c, fault("Pod"), pod("Pending"))?.command).toBe("kubectl describe pod -n shop api");
  });

  it("gives a clock fault its command for the node it names", () => {
    const step = faultStep(c, fault("pve2 clock off"), undefined);
    expect(step?.remedy).toBe("Run this on pve2:");
    expect(step?.command).toBe("timedatectl set-ntp true && chronyc makestep");
  });

  it("names the node, the CA's source and the control planes' VMs", () => {
    const nodes = [{ name: "a", machine: "web-cp-a", role: "control-plane" as const, vm: { id: 101, node: "pve1" } }];
    expect(faultStep(c, fault("pve3 not answering"), undefined)?.remedy).toBe(
      "Check that pve3 answers the other nodes.",
    );
    expect(faultStep({ ...c, nodes }, fault("etcd disk slow"), undefined)?.remedy).toBe(
      "Move the disks of web-cp-a (VM 101 on pve1) to a local SSD in Proxmox VE.",
    );
  });

  it("resumes a paused cluster before it renews certificates", () => {
    expect(faultStep(c, fault("Certificates expire", "Resume it first."), undefined)?.link?.label).toBe("Resume");
    expect(faultStep(c, fault("Certificates expire"), undefined)?.link?.label).toBe("Open machines");
  });

  it("gives a refused token the CA fix only when the certificate is the cause", () => {
    expect(
      faultStep(c, fault("Proxmox VE certificate not trusted", "cannot verify the certificate"), undefined),
    ).toStrictEqual(caFix());
    expect(faultStep(c, fault("Proxmox VE token refused", "bad secret"), undefined)).toBeUndefined();
  });

  it("gives the CA fix one command to a line, on the appliance's node", () => {
    const fetched = "curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh";
    const install = "sh install.sh --upgrade --proxmox-ca /etc/pve/pve-root-ca.pem";
    expect(caFix().command).toBe([fetched, install].join("\n"));
    expect(caFix().remedy).toBe("If Proxmox VE's own CA is not trusted, run as root on the appliance's node:");
    const untrusted = fault("Proxmox VE certificate not trusted", "cannot verify the certificate");
    expect(faultStep({ ...c, applianceNode: "pve2" }, untrusted, undefined)?.remedy).toContain(
      "appliance's node, pve2:",
    );
  });

  it("gives nothing for a fault Kubehenge has no fix for", () => {
    expect(faultStep(c, fault("Kubernetes out of support"), undefined)).toBeUndefined();
  });

  it("drops the server's install sentence", () => {
    expect(withoutInstall("It fails. On the Proxmox VE node, run sh install.sh --upgrade.")).toBe("It fails.");
  });
});
