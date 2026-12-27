import { Fragment, useState, type JSX } from "react";

import { useFleet } from "./fleet";
import { RequestCard } from "./request-card";
import { asker, destroys, headline, standingOf, upgradeRisk } from "./request-words";
import { live, toDecide, type AssistantRequest } from "./requests-api";
import { Link, match, usePath, useQuery } from "./router";
import { ReadSection, Status } from "./ui";

// What still waits or runs stands above what has ended.
const rank = (q: AssistantRequest): number => (live(q) ? 0 : 1);

function Row({ q }: { q: AssistantRequest }): JSX.Element {
  const clusters = useFleet()?.clusters ?? [];
  const { state, text } = standingOf(q);
  // A risk stops being a warning once somebody has decided.
  const risk = toDecide(q) ? "error" : "idle";
  return (
    <li>
      <Link className="request-row" to={`/approvals/${encodeURIComponent(q.id)}`}>
        <span className="request-what">{headline(q, clusters)}</span>
        {destroys(q) && <Status state={risk} text="Destructive" />}
        {upgradeRisk(q) && <Status state={risk} text="Upgrade finding" />}
        <span className="request-who">
          {q.assistant}
          {asker(q)}
        </span>
        {!(q.state === "waiting" && toDecide(q)) && <Status state={state} text={text} />}
      </Link>
    </li>
  );
}

function Requests({ all }: { all: AssistantRequest[] }): JSX.Element {
  const asked = useQuery("request");
  // A request's own address shows that request alone.
  const id = match("/approvals/:id", usePath())?.["id"];
  const linked = id ?? asked;
  // A single open request shows its card, which stays once it is decided or another arrives.
  const [single, setSingle] = useState<string>();
  const open = all.filter((q) => live(q));
  if (single === undefined && open.length === 1) {
    setSingle(open[0]?.id);
  }
  const shown = id === undefined ? all : all.filter((q) => q.id === id);
  if (shown.length === 0) {
    return (
      <section className="panel">
        <div className="box">
          <div className="state-row">
            <span>{id === undefined ? "Nothing to approve" : "No such request"}</span>
          </div>
        </div>
      </section>
    );
  }
  const sorted = shown.toSorted((a, b) => rank(a) - rank(b));
  const carded = sorted.find((q) => q.id === (id ?? asked ?? single));
  const rows = sorted.filter((q) => q !== carded);
  const groups = [
    { name: "Waiting", of: rows.filter((q) => live(q)) },
    { name: "Decided", of: rows.filter((q) => !live(q)) },
  ].filter((g) => g.of.length > 0);
  const headed = groups.length > 1;
  return (
    <div>
      {carded && <RequestCard key={carded.id} q={carded} linked={carded.id === linked} />}
      {groups.map((g) => (
        <Fragment key={g.name}>
          {headed && <h3 className="request-group">{g.name}</h3>}
          <ul className="panel request-rows" aria-label={headed ? g.name : "Requests"}>
            {g.of.map((q) => (
              <Row key={q.id} q={q} />
            ))}
          </ul>
        </Fragment>
      ))}
      {id !== undefined && (
        <p>
          <Link to="/approvals">All requests</Link>
        </p>
      )}
    </div>
  );
}

export function Approvals(): JSX.Element {
  const fleet = useFleet();
  const path = usePath();
  return (
    <section className="page" data-demo-on>
      <div className="page-head">
        <div className="page-title">
          <h2>Approvals</h2>
        </div>
      </div>
      {fleet && (
        <ReadSection read={{ data: fleet.requests, ...fleet.requestsRead }}>
          {(all) => <Requests key={path} all={all} />}
        </ReadSection>
      )}
    </section>
  );
}
