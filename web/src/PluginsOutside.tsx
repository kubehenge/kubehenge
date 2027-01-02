import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import type { PluginList, PluginReview, PluginSource } from "./types";
import { Dialog, ErrorBox, Field, Status, age, errorMessage, filled, sentence } from "./ui";

interface Acting {
  busy: boolean;
  said: string;
  problem: string;
  run: (step: () => Promise<{ message?: string }>) => Promise<boolean>;
}

export function useActing(reload: () => Promise<void>): Acting {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const [said, setSaid] = useState("");
  const run = async (step: () => Promise<{ message?: string }>): Promise<boolean> => {
    setBusy(true);
    setProblem("");
    setSaid("");
    try {
      const { message = "" } = await step();
      setSaid(sentence(message));
      await reload();
      return true;
    } catch (err) {
      setProblem(errorMessage(err));
      return false;
    } finally {
      setBusy(false);
    }
  };
  return { busy, said, problem, run };
}

const listNames = (values: string[]): string => (values.length === 0 ? "None" : values.join(", "));
const listRead = (values: string[], unread: string[]): string =>
  listNames(unread.length === 0 ? values : [...values, `unknown for ${unread.join(", ")}`]);

function ReviewDialog({
  review,
  from,
  onClose,
  onReviewed,
  reload,
}: {
  review: PluginReview;
  from: PluginSource;
  onClose: () => void;
  onReviewed: (r: Reviewed) => void;
  reload: () => Promise<void>;
}): JSX.Element {
  const { busy, problem, run } = useActing(reload);
  const [trusted, setTrusted] = useState(false);
  const keyChanged = review.keyChanged === true;
  const install = async (): Promise<void> => {
    const listed = from.index !== undefined;
    const asked = listed ? { ...from, version: review.version, sha256: review.sha256 } : from;
    if (await run(async () => api.installPlugin(review.name, asked))) {
      onClose();
    } else if (listed) {
      // The index may have moved since the review: show what it lists now.
      setTrusted(false);
      onReviewed({ review: await api.reviewPlugin(review.name, from).catch(() => review), from });
    }
  };
  const { unread = [] } = review;
  const facts = [
    ...(filled(review.replaces) ? [["Replaces", review.replaces] as const] : []),
    ...(filled(review.newKey) ? [["New key to trust", review.newKey] as const] : []),
    ...(unread.length > 0 ? [["Not read", listNames(unread)] as const] : []),
    ["Publisher", review.publisher] as const,
    ["Source", review.source] as const,
    ["Namespaces", listRead(review.namespaces, unread)] as const,
    ["Cluster-wide roles", listRead(review.roles, unread)] as const,
    ["Privileged or host access", listRead(review.privileged, unread)] as const,
    ["Downloads from", listRead(review.hosts, unread)] as const,
  ];
  return (
    <Dialog
      title={`Install ${review.title} ${review.version}`}
      onClose={onClose}
      onSubmit={() => {
        void install();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || (keyChanged && !trusted)}>
            Install
          </button>
        </>
      }
    >
      {review.warning !== "" && <p>{review.warning}</p>}
      {unread.length > 0 && (
        <p className="warning" role="alert">
          Some charts are unreachable. What they add is not shown.
        </p>
      )}
      <dl className="summary plugin-summary">
        {facts.map(([term, value]) => (
          <div className="plugin-fact" key={term}>
            <dt>{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      <p className="muted">Settings can change what a chart asks for.</p>
      {keyChanged && (
        <>
          <p className="warning" role="alert">
            Another key signs it than the installed one.
          </p>
          <label className="check">
            <input type="checkbox" checked={trusted} onChange={(e) => setTrusted(e.target.checked)} /> Trust the new key
          </label>
        </>
      )}
      <ErrorBox message={problem} />
    </Dialog>
  );
}

interface Reviewed {
  review: PluginReview;
  from: PluginSource;
}

const fileName = /^name:\s*["']?(?<name>[^"'\s#]+)/mu;
const exportedFile = /^kind:\s*PluginExport\s*$/mu;

function FilePicker({ label, onRead }: { label: string; onRead: (text: string) => void }): JSX.Element {
  return (
    <Field label={label}>
      {(id) => (
        <input
          id={id}
          type="file"
          onChange={(e) => {
            const [chosen] = e.target.files ?? [];
            void (async () => {
              onRead((await chosen?.text()) ?? "");
            })();
          }}
        />
      )}
    </Field>
  );
}

function FileDialog({ onClose, onReviewed }: { onClose: () => void; onReviewed: (r: Reviewed) => void }): JSX.Element {
  const [file, setFile] = useState("");
  const [signature, setSignature] = useState("");
  const [publicKey, setPublicKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const name = fileName.exec(file)?.groups?.["name"] ?? "";
  const exported = exportedFile.test(file);
  const review = async (): Promise<void> => {
    setBusy(true);
    setProblem("");
    try {
      const from = exported ? { file } : { file, signature, publicKey };
      onReviewed({ review: await api.reviewPlugin(name, from), from });
    } catch (err) {
      setProblem(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Install from file"
      onClose={onClose}
      onSubmit={() => {
        void review();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || name === "" || (!exported && signature === "")}>
            Review
          </button>
        </>
      }
    >
      <FilePicker label="Plugin file" onRead={setFile} />
      {!exported && (
        <>
          <FilePicker label="Signature file" onRead={setSignature} />
          <Field label="Publisher's key">
            {(id) => (
              <input id={id} value={publicKey} spellCheck={false} onChange={(e) => setPublicKey(e.target.value)} />
            )}
          </Field>
        </>
      )}
      <ErrorBox message={problem} />
    </Dialog>
  );
}

function IndexDialog({ onClose, reload }: { onClose: () => void; reload: () => Promise<void> }): JSX.Element {
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [publicKey, setPublicKey] = useState("");
  const { busy, problem, run } = useActing(reload);
  const fields = [
    ["Name", name, setName],
    ["Address", url, setUrl],
    ["Publisher's key", publicKey, setPublicKey],
  ] as const;
  return (
    <Dialog
      title="Add index"
      onClose={onClose}
      onSubmit={() => {
        void (async () => {
          if (await run(async () => api.addPluginIndex(name, { url, publicKey }))) {
            onClose();
          }
        })();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || name === "" || url === "" || publicKey === ""}>
            Add
          </button>
        </>
      }
    >
      {fields.map(([label, value, change]) => (
        <Field key={label} label={label}>
          {(id) => <input id={id} value={value} spellCheck={false} onChange={(e) => change(e.target.value)} />}
        </Field>
      ))}
      <ErrorBox message={problem} />
    </Dialog>
  );
}

export function OutsidePlugins({ list, reload }: { list: PluginList; reload: () => Promise<void> }): JSX.Element {
  const [adding, setAdding] = useState<"file" | "index">();
  const [reviewed, setReviewed] = useState<Reviewed>();
  const { busy, said, problem, run } = useActing(reload);
  const { blocked, indexes = [], offers = [] } = list;
  const closeReview = (): void => {
    setReviewed(undefined);
  };
  const offered = async (name: string, index: string): Promise<void> => {
    const from = { index };
    await run(async () => {
      setReviewed({ review: await api.reviewPlugin(name, from), from });
      return {};
    });
  };
  return (
    <div className="box">
      <h3>Other plugins</h3>
      <div className="actions">
        <GateButton
          reason={blocked}
          onClick={() => {
            setAdding("file");
          }}
        >
          Install from file
        </GateButton>
        <GateButton
          reason={blocked}
          onClick={() => {
            setAdding("index");
          }}
        >
          Add index
        </GateButton>
      </div>
      {said !== "" && <output className="muted plugin-text">{said}</output>}
      <ErrorBox message={problem} />
      {offers.length > 0 && (
        <ul className="plugin-list">
          {offers.map((o) => (
            <li className="plugin-row" key={`${o.index}/${o.name}`}>
              <h4 className="plugin-name">{o.name}</h4>
              <span className="plugin-version">
                {o.version} from {o.index}
              </span>
              <div className="actions plugin-actions">
                <GateButton
                  reason={blocked}
                  disabled={busy}
                  ariaLabel={`Install ${o.name}`}
                  onClick={() => {
                    void offered(o.name, o.index);
                  }}
                >
                  Install
                </GateButton>
              </div>
            </li>
          ))}
        </ul>
      )}
      {indexes.length > 0 && (
        <ul className="plugin-list">
          {indexes.map((i) => (
            <li className="plugin-row" key={i.name}>
              <h4 className="plugin-name">Index {i.name}</h4>
              <span className="plugin-version plugin-text">{i.url}</span>
              {filled(i.message) ? (
                <Status state="warning" text={i.message} />
              ) : (
                <span>{filled(i.read) ? `Read ${age(i.read)} ago` : "Not read yet"}</span>
              )}
              <div className="actions plugin-actions">
                <GateButton
                  reason={blocked}
                  disabled={busy}
                  ariaLabel={`Remove index ${i.name}`}
                  onClick={() => {
                    void run(async () => api.removePluginIndex(i.name));
                  }}
                >
                  Remove
                </GateButton>
              </div>
            </li>
          ))}
        </ul>
      )}
      {adding === "file" && (
        <FileDialog
          onClose={() => {
            setAdding(undefined);
          }}
          onReviewed={(r) => {
            setAdding(undefined);
            setReviewed(r);
          }}
        />
      )}
      {adding === "index" && (
        <IndexDialog
          reload={reload}
          onClose={() => {
            setAdding(undefined);
          }}
        />
      )}
      {reviewed !== undefined && (
        <ReviewDialog
          review={reviewed.review}
          from={reviewed.from}
          reload={reload}
          onClose={closeReview}
          onReviewed={setReviewed}
        />
      )}
    </div>
  );
}
