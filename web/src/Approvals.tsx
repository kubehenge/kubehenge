import type { JSX } from "react";

export function Approvals(): JSX.Element {
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Approvals</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <div className="state-row">
            <span>Nothing to approve</span>
          </div>
        </div>
      </section>
    </section>
  );
}
