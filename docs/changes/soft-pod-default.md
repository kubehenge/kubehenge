### Before you upgrade

- Applying the management cluster with this release replaces the control planes of every cluster neither CIS nor `restricted`, whatever its level. Each needs a [spare address](install.md#network-and-addresses).
- A cluster with no Pod Security level set then allows every pod, not `baseline`. A CIS cluster stays `restricted`.
- To keep `baseline`, set it before the management cluster is applied, which by default starts by itself after you upgrade Kubehenge.
- The 0.7.1 interface saves nothing for a cluster already on `baseline`, so use `kubectl` on the management cluster for a cluster without a `podSecurity` variable.
- Command: `kubectl -n <ns> patch cluster <name> --type=json -p '[{"op":"add","path":"/spec/topology/variables/-","value":{"name":"podSecurity","value":{"admission":"baseline"}}}]'`.

### Changed

- New clusters allow privileged and host-access pods. Stricter Pod Security is chosen per cluster.
- `kubectl` warns of Pod Security only at the level the cluster enforces. The audit log still records `restricted`.
