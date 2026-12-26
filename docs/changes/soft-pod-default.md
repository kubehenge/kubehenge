### Before you upgrade

- A cluster with no Pod Security level set now allows every pod, not `baseline`. Set `podSecurity.admission` to `baseline` to keep it.

### Changed

- New clusters allow privileged and host-access pods. Stricter Pod Security is chosen per cluster.
- `kubectl` warns of Pod Security only at the level the cluster enforces. The audit log still records `restricted`.
