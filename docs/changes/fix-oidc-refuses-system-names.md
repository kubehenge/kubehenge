### Fixed

- **Sign-in:** a cluster's API server now refuses an OpenID Connect token whose user name or any group starts with `system:`, whatever the prefixes, so an empty prefix can no longer grant `system:masters`.
