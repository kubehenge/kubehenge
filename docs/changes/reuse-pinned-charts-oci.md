### Changed

- Cilium, cert-manager, kube-prometheus-stack, Loki, Alloy, Argo CD, Traefik, Kyverno and Kyverno's policies install from their publishers' own OCI registries (`ghcr.io` and `quay.io`) instead of their chart repositories. The charts are the same. A site that mirrors `helm.cilium.io`, `charts.jetstack.io` or the other repository hosts of these charts mirrors `ghcr.io` and `quay.io` instead ([Mirroring the charts](clusters.md#mirroring-the-charts)).
