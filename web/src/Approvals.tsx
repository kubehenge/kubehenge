import type { JSX } from "react";

import { useFleet } from "./fleet";
import { RequestCard } from "./request-card";
import { toDecide, type AssistantRequest } from "./requests-api";
import { useQuery } from "./router";
import { ReadSection } from "./ui";

// What still waits or runs stands above what has ended.
const rank = (q: AssistantRequest): number => (toDecide(q) || q.state === "acting" ? 0 : 1);

function Requests({ all }: { all: AssistantRequest[] }): JSX.Element {
  const linked = useQuery("request");
  if (all.length === 0) {
    return (
      <section className="panel">
        <div className="box">
          <div className="state-row">
            <span>Nothing to approve</span>
          </div>
        </div>
      </section>
    );
  }
  return (
    <div>
      {all
        .toSorted((a, b) => rank(a) - rank(b))
        .map((q) => (
          <RequestCard key={q.id} q={q} linked={q.id === linked} />
        ))}
    </div>
  );
}

export function Approvals(): JSX.Element {
  const fleet = useFleet();
  return (
    <section className="page" data-demo-on>
      <div className="page-head">
        <div className="page-title">
          <h2>Approvals</h2>
        </div>
      </div>
      {fleet && (
        <ReadSection read={{ data: fleet.requests, ...fleet.requestsRead }}>
          {(all) => <Requests all={all} />}
        </ReadSection>
      )}
    </section>
  );
}
