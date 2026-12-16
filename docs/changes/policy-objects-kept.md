### Fixed

- **Autoscaler:** deleting the ConfigMap `kubehenge-autoscaler` no longer blocks every change to machines. The controller makes it again at once, and the autoscaled clusters' entries come back.
- **Certificates:** a deleted or unreadable cluster CA Secret no longer gets a new CA made over it. The cluster is held with the condition `IngressCAGone` and an event until the Secret is restored.
