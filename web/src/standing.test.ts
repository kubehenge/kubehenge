import { describe, expect, it } from "vitest";

import { standing } from "./fleet";
import fixture from "./standing.cases.json";
import type { Cluster, FleetHealth } from "./types";

describe("the standing of a cluster", () => {
  it.each(fixture.cases)("$name", (c) => {
    // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the fixture is JSON of the server's answer
    const cluster = { ...fixture.base, ...c.cluster } as unknown as Cluster;
    // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the fixture is JSON of the server's answer
    const [health] = c.health as unknown as FleetHealth[];
    const { group, verdict } = standing(cluster, health, Date.parse(fixture.now));
    expect({ group, verdict }).toStrictEqual(c.expect);
  });
});
