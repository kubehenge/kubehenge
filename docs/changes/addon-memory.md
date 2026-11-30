### Changed

- **Add-on memory:** the memory each control plane needs with monitoring, logs, Kyverno, Istio, Headlamp and a load balancer is higher, as a real RKE2 install of them filled 4 GiB control planes. The interface and the server both ask for the new minimum.
