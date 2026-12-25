import type { JSX } from "react";

export function Assistants(): JSX.Element {
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Assistants</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <div className="state-row">
            <span>No assistants yet</span>
          </div>
        </div>
      </section>
    </section>
  );
}
