import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import type { SetupStatus } from "./types";
import {
  Dialog,
  ErrorBox,
  Field,
  Info,
  Status,
  errorMessage,
  minPassphrase,
  passphraseMissing,
  passphraseShort,
} from "./ui";

// RequirePassphrase shows whether a state passphrase is set and the one action that changes it. The
// passphrase opens the management cluster's state: it is asked for before the admin kubeconfig is
// given out or an etcd snapshot is restored.
export function RequirePassphrase({
  status,
  running = false,
  onChanged,
}: {
  status: SetupStatus;
  running?: boolean;
  onChanged: () => void;
}): JSX.Element {
  const [asking, setAsking] = useState(false);
  const on = status.passphraseRequired === true;
  return (
    <div className="box">
      <h3>
        State passphrase{" "}
        <Info about="state passphrase">
          Asked for before you download credentials, change backups or restore the management cluster.
        </Info>
      </h3>
      <div className="state-row">
        <Status state={on ? "ok" : "idle"} text={on ? "Set" : "Not set"} />
        <GateButton
          className={on ? "" : "primary"}
          reason={running ? "Available once the run ends" : undefined}
          onClick={() => setAsking(true)}
        >
          {on ? "Remove" : "Set a passphrase"}
        </GateButton>
      </div>
      {asking && (
        <SwitchDialog
          on={on}
          current={status.passphrase === true}
          onClose={() => setAsking(false)}
          onDone={() => {
            setAsking(false);
            onChanged();
          }}
        />
      )}
    </div>
  );
}

// SwitchDialog asks for the passphrase in force, when there is one, and a new one to require.
function SwitchDialog({
  on,
  current,
  onClose,
  onDone,
}: {
  on: boolean;
  current: boolean;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [next, setNext] = useState("");
  const [repeat, setRepeat] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  // Nothing is marked until the form is sent, then the first thing wrong is said.
  let problem: string | undefined;
  if (passphraseMissing(current, passphrase)) {
    problem = "Enter the state passphrase.";
  } else if (!on && passphraseShort(next)) {
    problem = `The new passphrase needs at least ${minPassphrase} characters.`;
  } else if (!on && next !== repeat) {
    problem = "The passphrases do not match.";
  }
  const submit = async (): Promise<void> => {
    if (problem !== undefined) {
      setError(problem);
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.statePassphrase(!on, passphrase, next);
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={on ? "Remove the state passphrase" : "Set a state passphrase"}
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy}>
            {on ? "Remove" : "Set"}
          </button>
        </>
      }
    >
      <p>The old key still opens older exports and backups.</p>
      {current && (
        <PasswordField label="State passphrase" value={passphrase} onChange={setPassphrase} auto="current-password" />
      )}
      {!on && (
        <PasswordField
          label="New passphrase"
          hint={`At least ${minPassphrase} characters`}
          value={next}
          onChange={setNext}
          auto="new-password"
        />
      )}
      {!on && (
        <PasswordField
          label="Repeat passphrase"
          error={repeat !== "" && repeat !== next ? "Does not match" : undefined}
          value={repeat}
          onChange={setRepeat}
          auto="new-password"
        />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function PasswordField({
  label,
  hint,
  error,
  value,
  onChange,
  auto,
}: {
  label: string;
  hint?: string;
  error?: string | undefined;
  value: string;
  onChange: (v: string) => void;
  auto: string;
}): JSX.Element {
  return (
    <Field label={label} hint={hint} error={error}>
      {(id) => (
        <input id={id} type="password" autoComplete={auto} value={value} onChange={(e) => onChange(e.target.value)} />
      )}
    </Field>
  );
}
