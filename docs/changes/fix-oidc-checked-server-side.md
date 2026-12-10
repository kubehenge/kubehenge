### Fixed

- **Sign-in:** a cluster's `oidc` variable set through kubectl, GitOps or the CLI is now refused when an issuer is listed twice, has a query, or its certificate authority holds no PEM certificate, as the interface already did, instead of stopping the API server on the next rollout.
