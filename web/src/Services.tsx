import { useState, type JSX } from "react";

import { api } from "./api";
import { createNeeds, GateButton, Submit } from "./blocked";
import { clusterPath } from "./cluster-paths";
import { Link, navigate } from "./router";
import type { SharedServices, ServicesState, Session, RegistryPush } from "./types";
import {
  Copy,
  Dialog,
  ErrorBox,
  ReadError,
  Skeleton,
  Status,
  errorMessage,
  pollIdle,
  pollRunning,
  saveFile,
  usePoll,
  type Health,
} from "./ui";

const states: Record<ServicesState, { state: Health | "idle"; text: string }> = {
  settingUp: { state: "progress", text: "Setting up" },
  ready: { state: "ok", text: "Ready" },
  full: { state: "error", text: "Full" },
  off: { state: "idle", text: "Off" },
  lost: { state: "error", text: "Cluster deleted" },
};

const pushNeeds = "Needs the setup rights on /.";

export function Services(): JSX.Element {
  const read = usePoll(
    async () => {
      const [services, session] = await Promise.all([api.services(), api.session()]);
      return { services, session };
    },
    (d) => (d?.services.state === "settingUp" ? pollRunning : pollIdle),
  );
  const { data } = read;
  return (
    <section className="panel">
      <ReadError read={read} />
      {data === undefined && read.error === undefined && <Skeleton rows={4} />}
      {data !== undefined && <Shown services={data.services} session={data.session} reload={read.reload} />}
    </section>
  );
}

function Shown({
  services: s,
  session,
  reload,
}: {
  services: SharedServices;
  session: Session;
  reload: () => Promise<void>;
}): JSX.Element {
  const noCreate = session.canCreate === true ? undefined : createNeeds;
  const { cluster, registry } = s;
  if (cluster === undefined) {
    return (
      <div className="box">
        <p>A services cluster runs a registry for your other clusters.</p>
        <div className="actions">
          <GateButton className="primary" reason={noCreate} onClick={() => navigate("/clusters/new?services=new")}>
            Set up
          </GateButton>
          {noCreate !== undefined && <span className="action-reason">{noCreate}</span>}
        </div>
      </div>
    );
  }
  const lost = s.state === "lost";
  const address = registry?.address;
  const shown = states[s.state ?? "settingUp"];
  return (
    <>
      <div className="box">
        <h3>Registry</h3>
        <dl className="summary">
          <dt>State</dt>
          <dd>
            <Status state={shown.state} text={shown.text} />
          </dd>
          {address !== undefined && (
            <>
              <dt>Address</dt>
              <dd>
                <code>{address}</code> <Copy text={address} label="Copy" ariaLabel="Copy address" />
                {!lost && s.state !== "off" && <p className="muted">Anyone on the network can pull.</p>}
              </dd>
            </>
          )}
          {registry?.sizeGiB !== undefined && registry.enabled && (
            <>
              <dt>Disk size</dt>
              <dd>{registry.sizeGiB} GiB</dd>
            </>
          )}
          <dt>Cluster</dt>
          <dd>{lost ? cluster.name : <Link to={clusterPath(cluster.namespace, cluster.name)}>{cluster.name}</Link>}</dd>
          {s.ca !== undefined && (
            <>
              <dt>Certificate</dt>
              <dd>
                <button type="button" onClick={() => saveFile(new Blob([s.ca ?? ""]), "kubehenge-services-ca.crt")}>
                  Download CA
                </button>
              </dd>
            </>
          )}
          {s.message !== undefined && (
            <>
              <dt>Last error</dt>
              <dd>{s.message}</dd>
            </>
          )}
        </dl>
        {lost && (
          <Lost address={s.address ?? ""} noCreate={noCreate} maySetUp={session.canUseTargetKeys} reload={reload} />
        )}
      </div>
      {(s.state === "ready" || s.state === "full") && address !== undefined && (
        <Push address={address} maySetUp={session.canUseTargetKeys} />
      )}
    </>
  );
}

function Command({ title, text }: { title: string; text: string }): JSX.Element {
  return (
    <div className="right">
      <h4>{title}</h4>
      <code className="command">{text}</code>
      <Copy text={text} label="Copy command" ariaLabel={`Copy command: ${title}`} />
    </div>
  );
}

function Push({ address, maySetUp }: { address: string; maySetUp: boolean | undefined }): JSX.Element {
  const [shown, setShown] = useState<RegistryPush>();
  const [error, setError] = useState<string>();
  const show = async (): Promise<void> => {
    setError(undefined);
    try {
      setShown(await api.servicesPush());
    } catch (err) {
      setError(errorMessage(err));
    }
  };
  return (
    <div className="box">
      <h3>Push</h3>
      <Command title="Sign in" text={`docker login ${address} -u push`} />
      <Command title="Push an image" text={`docker push ${address}/local/my-app:1.0`} />
      <dl className="summary">
        <dt>User</dt>
        <dd>
          <code>push</code>
        </dd>
        <dt>Password</dt>
        <dd>
          {shown === undefined ? (
            <>
              <GateButton
                reason={maySetUp === true ? undefined : pushNeeds}
                onClick={() => {
                  void show();
                }}
              >
                Show password
              </GateButton>
              {maySetUp !== true && <span className="action-reason">{pushNeeds}</span>}
            </>
          ) : (
            <>
              <code>{shown.password}</code> <Copy text={shown.password} label="Copy" ariaLabel="Copy password" />{" "}
              <button type="button" onClick={() => setShown(undefined)}>
                Hide
              </button>
            </>
          )}
        </dd>
      </dl>
      <ErrorBox message={error} />
    </div>
  );
}

function Lost({
  address,
  noCreate,
  maySetUp,
  reload,
}: {
  address: string;
  noCreate: string | undefined;
  maySetUp: boolean | undefined;
  reload: () => Promise<void>;
}): JSX.Element {
  const [asking, setAsking] = useState(false);
  const noForget = maySetUp === true ? undefined : pushNeeds;
  const why = noCreate ?? noForget;
  return (
    <>
      <p>Its images were deleted with it.</p>
      <div className="actions">
        <GateButton className="primary" reason={noCreate} onClick={() => navigate("/clusters/new?services=again")}>
          Create again
        </GateButton>
        <GateButton className="danger" write reason={noForget} onClick={() => setAsking(true)}>
          Forget
        </GateButton>
        {why !== undefined && <span className="action-reason">{why}</span>}
      </div>
      {asking && (
        <Forget
          address={address}
          onClose={() => setAsking(false)}
          onForgotten={() => {
            setAsking(false);
            void reload();
          }}
        />
      )}
    </>
  );
}

function Forget({
  address,
  onClose,
  onForgotten,
}: {
  address: string;
  onClose: () => void;
  onForgotten: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const forget = async (): Promise<void> => {
    setBusy(true);
    try {
      await api.forgetServices();
      onForgotten();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Forget services cluster"
      onClose={onClose}
      onSubmit={() => {
        void forget();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} className="danger">
            Forget
          </Submit>
        </>
      }
    >
      <p>{`The address ${address}, the CA and the push password are lost.`}</p>
      <p>Machines that trusted the CA need the new one.</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
