import { useEffect, useState, type JSX } from "react";

import { api } from "./api";
import type { ProblemOutcome, RunInfo } from "./types";
import { bundleName, Dialog, errorMessage, ErrorBox, saveFile } from "./ui";

/**
 * ReportProblem is the action beside a failed run. It names a known cause with its fix, or else
 * offers the redacted support bundle and the bug form prefilled. Nothing is sent from here.
 */
export function ReportProblem({ run }: { run: RunInfo }): JSX.Element | null {
  const [open, setOpen] = useState(false);
  if (run.state !== "failed" || run.error === undefined) {
    return null;
  }
  return (
    <>
      <button type="button" className="report-problem" onClick={() => setOpen(true)}>
        Report a problem
      </button>
      {open && <ReportDialog run={run} onClose={() => setOpen(false)} />}
    </>
  );
}

function ReportDialog({ run, onClose }: { run: RunInfo; onClose: () => void }): JSX.Element {
  const [outcome, setOutcome] = useState<ProblemOutcome>();
  const [problem, setProblem] = useState<string>();
  const [saved, setSaved] = useState(false);
  const scope = scopeOf(run);
  useEffect(() => {
    let current = true;
    const ask = async (): Promise<void> => {
      try {
        const found = await api.reportProblem(scopeOf(run), { step: run.what, error: run.error ?? "" });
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
  }, [run]);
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
        <p>Download the bundle and attach it to the form. It holds no Secret, and Kubehenge sends nothing.</p>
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
