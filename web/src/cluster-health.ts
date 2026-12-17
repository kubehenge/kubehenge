import { api } from "./api";
import type { ClusterHealth } from "./types";
import { pollCache, pollIdle, usePoll, type Poll } from "./ui";

export const pollUnwell = 10_000;

const healthCache = pollCache<ClusterHealth>();

export function useClusterHealth(c: { namespace: string; name: string }): Poll<ClusterHealth> {
  return usePoll(
    async () => api.health(c.namespace, c.name),
    (shown) => (shown?.verdict === "healthy" ? pollIdle : pollUnwell),
    { cache: healthCache, key: `${c.namespace}/${c.name}` },
  );
}
