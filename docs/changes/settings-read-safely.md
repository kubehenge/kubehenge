### Fixed

- **Template builds:** a request key in the template requests ConfigMap that does not read is dropped with a warning in the controller log, and the other requests build as usual.
- **Node customisation:** an empty or malformed audit webhook kubeconfig, or an empty node file Secret, marks the cluster `NodeCustomisationInvalid` and rolls no nodes.
