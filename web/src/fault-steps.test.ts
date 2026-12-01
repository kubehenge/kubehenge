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
    const step = faultStep(c, fault("Proxmox VE node pve2 clock is off by 1m"), undefined);
    expect(step?.remedy).toBe("Run this on pve2:");
    expect(step?.command).toBe("timedatectl set-ntp true && chronyc makestep");
  });

  it("resumes a paused cluster before it renews certificates", () => {
    expect(faultStep(c, fault("Certificates expire", "Resume it first."), undefined)?.link?.label).toBe("Resume");
    expect(faultStep(c, fault("Certificates expire"), undefined)?.link?.label).toBe("Open machines");
  });

  it("gives a refused token the CA fix only when the certificate is the cause", () => {
    expect(faultStep(c, fault("Proxmox VE access refused", "cannot verify the certificate"), undefined)).toBe(caFix);
    expect(faultStep(c, fault("Proxmox VE access refused", "bad secret"), undefined)).toBeUndefined();
  });

  it("fetches the Proxmox VE CA in the same command that installs it", () => {
    expect(caFix.command).toBe(
      "curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh && scp root@<node>:/etc/pve/pve-root-ca.pem . && sh install.sh --upgrade --proxmox-ca pve-root-ca.pem",
    );
  });

  it("gives nothing for a fault Kubehenge has no fix for", () => {
    expect(faultStep(c, fault("Kubernetes out of support"), undefined)).toBeUndefined();
  });

  it("drops the server's install sentence", () => {
    expect(withoutInstall("It fails. On the Proxmox VE node, run sh install.sh --upgrade.")).toBe("It fails.");
  });
});
