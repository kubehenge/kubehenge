### Added

- **Shared Argo CD:** a cluster can be deployed to from the services cluster's Argo CD, without running its own. Offer it with `servicesHost.gitops`.
- **One cluster each:** every such cluster gets its own project, which allows deploying to that cluster only, and a token renewed daily.
- **Moving keeps workloads:** a cluster moves to the shared Argo CD and back without anything it runs being deleted.
