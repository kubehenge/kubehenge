import { useState, type JSX } from "react";

import { api, isDemo } from "./api";
import { GateButton, Reason } from "./blocked";
import { ErrorBox, Field, Info, errorMessage, passphraseShort, saveFile, sentence, useStatePassphrase } from "./ui";

// Credentials hands an administrator the management cluster's own admin credentials, for repairs beyond
// the interface. They come out of the encrypted state, which asks for its passphrase only where one is
// required. The talosconfig is kept apart from the first run on, so it downloads while a run goes on.
export function Credentials({ running }: { running: boolean }): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const short = ask && passphraseShort(passphrase);

  const download = async (name: "kubeconfig" | "talosconfig") => {
    setBusy(true);
    setError(undefined);
    try {
      saveFile(await api.credential(name, passphrase), `management.${name}`);
      setPassphrase("");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const passphraseNeeded = short ? "Enter the state passphrase" : undefined;
  const kubeReason = running ? "The kubeconfig is available once the run ends" : passphraseNeeded;

  // A form, so that password managers fill in the passphrase. It has two actions and no default one.
  return (
    <form className="box" onSubmit={(e) => e.preventDefault()}>
      <h3>
        Admin credentials{" "}
        <Info about="admin credentials">
          Admin files for kubectl and talosctl. Use them when the interface cannot reach the management cluster.
        </Info>
      </h3>
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <div className="actions">
        <GateButton
          write
          disabled={busy}
          reason={kubeReason}
          onClick={() => {
            void download("kubeconfig");
          }}
        >
          Download admin kubeconfig
        </GateButton>
        <GateButton
          write
          disabled={busy}
          reason={passphraseNeeded}
          onClick={() => {
            void download("talosconfig");
          }}
        >
          Download admin talosconfig
        </GateButton>
        <Reason block={kubeReason === undefined ? undefined : { why: kubeReason }} />
      </div>
      {/* The demo refuses every download by design, which is a note and not a fault. */}
      {isDemo() && error !== undefined ? (
        <output className="muted">{sentence(error)}</output>
      ) : (
        <ErrorBox message={error} />
      )}
    </form>
  );
}
