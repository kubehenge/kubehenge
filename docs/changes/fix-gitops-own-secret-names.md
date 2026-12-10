### Fixed

- **GitOps:** a Secret of your own named `kubehenge-repository`, `kubehenge-oidc-client`, `kubehenge-gitops` or `kubehenge-flux-web` in `existingSecret` is now refused, since Kubehenge deleted it on every reconcile and the sync failed.
