import type { JSX } from "react";

import { useFleet } from "./fleet";
import { toDecide } from "./requests-api";
import { Link } from "./router";

/** ApprovalsLink is the way to the Approvals page, with how many requests wait. */
export function ApprovalsLink({ path }: { path: string }): JSX.Element {
  const waiting = useFleet()?.requests?.filter((q) => toDecide(q)).length ?? 0;
  return (
    <Link to="/approvals" current={path === "/approvals"}>
      Approvals
      {waiting > 0 && (
        <>
          {" "}
          <span className="count">{waiting}</span>
          <span className="visually-hidden"> waiting</span>
        </>
      )}
    </Link>
  );
}
