### Fixed

- **Template builds:** a network drop of a few minutes no longer ends a template build, and a cut-off VM create is rolled back.
- **Template builds:** a removed leftover build VM now takes its seed image with it.
- **Template requests:** a restart while a requested build starts no longer loses the request.
