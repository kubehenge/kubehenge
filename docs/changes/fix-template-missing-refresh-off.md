### Fixed

- **Templates:** with the template refresh switched off, a cluster whose machines need a template the pool has no build of, such as after an upgrade to a new Kubernetes version, now shows the `TemplateMissing` condition with the reason `RefreshOff` and the command that builds the template. It stalled with nothing named before.
