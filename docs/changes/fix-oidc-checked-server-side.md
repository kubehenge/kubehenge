### Fixed

- **Sign-in:** a cluster's `oidc` variable set through kubectl, GitOps or the CLI is now refused for a repeated issuer, an issuer with a query, or a CA without a PEM certificate, as in the interface.
