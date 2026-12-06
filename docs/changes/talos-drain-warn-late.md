### Changed

- **Talos upgrades:** the `TalosDrainBlocked` warning appears only once pods have refused to leave a node for 5 minutes, so a disruption budget that holds an eviction for a few seconds no longer warns. The start of the hold is kept in `kubehenge.dev/talos-held-since` on the cluster and survives a restart.
