import { useEffect, useMemo, useState, type JSX } from "react";

import { api } from "./api";
import type { Cluster, ClusterHealth, ProblemOutcome, RunInfo } from "./types";
import { bundleName, Dialog, errorMessage, ErrorBox, saveFile } from "./ui";

/**
 * ReportProblem is the action beside a failed run. It names a known cause with its fix, or else
 * offers the redacted support bundle and the bug form prefilled. Nothing is sent from here.
 */
export function ReportProblem({ run }: { run: RunInfo }): JSX.Element | null {
  const failure = useMemo(() => ({ scope: scopeOf(run), step: run.what, error: run.error ?? "" }), [run]);
  if (run.state !== "failed" || run.error === undefined) {
    return null;
  }
  return <ReportButton failure={failure} />;
}

/**
 * ReportClusterProblem is the same action for a cluster that is stuck or Degraded with no failed run,
 * which Health offers beside its verdict.
 */
export function ReportClusterProblem({
  cluster: c,
  health: h,
}: {
  cluster: Cluster;
  health: ClusterHealth;
}): JSX.Element | null {
  const first = h.attention.find((a) => a.severity !== "progress");
  const unwell = h.verdict === "degraded" || h.verdict === "unreachable" || first !== undefined;
  const error =
    first === undefined ? h.verdict : `${first.what}${first.message === undefined ? "" : `: ${first.message}`}`;
  const failure = useMemo(
    () => ({ scope: { namespace: c.namespace, cluster: c.name }, step: `Health: ${h.verdict}`, error }),
    [c.namespace, c.name, h.verdict, error],
  );
  return unwell && c.allowed.kubeconfig ? <ReportButton failure={failure} /> : null;
}

interface Failure {
  scope: { namespace: string; cluster: string } | undefined;
  step: string;
  error: string;
}

function ReportButton({ failure }: { failure: Failure }): JSX.Element {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="report-problem" onClick={() => setOpen(true)}>
        Report a problem
      </button>
      {open && <ReportDialog failure={failure} onClose={() => setOpen(false)} />}
    </>
  );
}

function ReportDialog({ failure, onClose }: { failure: Failure; onClose: () => void }): JSX.Element {
  const [outcome, setOutcome] = useState<ProblemOutcome>();
  const [problem, setProblem] = useState<string>();
  const [saved, setSaved] = useState(false);
  const { scope } = failure;
  useEffect(() => {
    let current = true;
    const ask = async (): Promise<void> => {
      try {
        const found = await api.reportProblem(failure.scope, { step: failure.step, error: failure.error });
        if (current) {
          setOutcome(found);
        }
      } catch (err) {
        if (current) {
          setProblem(errorMessage(err));
        }
      }
    };
    void ask();
    return () => {
      current = false;
    };
  }, [failure]);
  const download = async (): Promise<void> => {
    setProblem(undefined);
    try {
      if (scope === undefined) {
        saveFile(await api.managementBundle(), bundleName("kubehenge", "management"));
      } else {
        saveFile(await api.supportBundle(scope.namespace, scope.cluster), bundleName(scope.namespace, scope.cluster));
      }
      setSaved(true);
    } catch (err) {
      setProblem(errorMessage(err));
    }
  };
  const cause = outcome?.cause;
  return (
    <Dialog
      title="Report a problem"
      onClose={onClose}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Close
          </button>
          {outcome?.url !== undefined && (
            <>
              <button
                type="button"
                onClick={() => {
                  void download();
                }}
              >
                Download the bundle
              </button>
              <a className="button primary" href={outcome.url} target="_blank" rel="noreferrer">
                Open the report form
              </a>
            </>
          )}
        </>
      }
    >
      {outcome === undefined && problem === undefined && <p className="muted">Checking known causes…</p>}
      {cause !== undefined && (
        <>
          <p>
            <strong>Known cause.</strong> {cause.what}.
          </p>
          <p>{cause.fix}</p>
        </>
      )}
      {outcome?.url !== undefined && (
        <p>
          Download the bundle and attach it to the form. Secrets are left out and logs redacted, but a log can hold one:
          read the bundle first. Kubehenge sends nothing.
        </p>
      )}
      {saved && <p className="muted">Bundle saved.</p>}
      <ErrorBox message={problem} />
    </Dialog>
  );
}

// scopeOf is the cluster a run belongs to, or none for the management cluster and the appliance.
function scopeOf(run: RunInfo): { namespace: string; cluster: string } | undefined {
  return run.namespace !== undefined && run.cluster !== undefined
    ? { namespace: run.namespace, cluster: run.cluster }
    : undefined;
}
