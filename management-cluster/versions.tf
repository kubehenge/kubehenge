terraform {
  # Ephemeral resources and write-only arguments need 1.11.
  required_version = ">= 1.11"

  required_providers {
    proxmox = {
      source  = "bpg/proxmox"
      version = "~> 0.125"
    }
    talos = {
      source  = "siderolabs/talos"
      version = "~> 0.12"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 3.3"
    }
  }
}

locals {
  versions = merge(local.tested_versions, var.version_overrides)

  tested_versions = {
    # renovate: datasource=github-releases depName=siderolabs/talos
    talos = "v1.14.8"
    # renovate: datasource=github-releases depName=kubernetes/kubernetes
    kubernetes = "v1.37.4"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api
    cluster_api = "v1.15.0"
    # renovate: datasource=github-releases depName=ionos-cloud/cluster-api-provider-proxmox
    capmox = "v0.9.2"
    # renovate: datasource=github-releases depName=rancher/cluster-api-provider-rke2
    rke2 = "v0.27.4"
    # renovate: datasource=github-releases depName=k3s-io/cluster-api-k3s
    k3s = "v0.5.1"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api-ipam-provider-in-cluster
    ipam_in_cluster = "v1.1.1"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api-addon-provider-helm
    helm_addon = "v0.6.6"
    # Talos's providers come from Kubehenge's forks: upstream's are on Cluster API's removed v1beta1
    # contract, and its control-plane provider has no TalosControlPlaneTemplate.
    # renovate: datasource=github-releases depName=kubehenge/cluster-api-bootstrap-provider-talos
    talos_bootstrap = "v0.7.0"
    # renovate: datasource=github-releases depName=kubehenge/cluster-api-control-plane-provider-talos
    talos_control_plane = "v0.6.0"
  }

  cert_manager = {
    # renovate: datasource=docker depName=quay.io/jetstack/charts/cert-manager
    chart = "v1.21.3@sha256:e482675aec32862d323a9218293ff7de81192337998615e4378c56498473f240"
    images = {
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-controller
      controller = "v1.21.3@sha256:9f4f96a33c7774cef24466fcd85031997531a03a8d117f151126baa8d1290dcc"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-webhook
      webhook = "v1.21.3@sha256:055ac8e9de6a0ba6763794838fe38944acc650f68ebe1b01dd8be079e580f458"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-cainjector
      cainjector = "v1.21.3@sha256:083d0e906f8eb44e255fe4ff817ae54e49f9ed82e22f1011bb4e9e4f4b8a641f"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-startupapicheck
      startupapicheck = "v1.21.3@sha256:1c519d4afca1413d1e4ccd78bdc756184418ab55a34569a3b3de39d32f9974e1"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-acmesolver
      acmesolver = "v1.21.3@sha256:c8c1225bb2fe8ab37a330b77f0d8c2ee6a41210fcb54fc07ca606ab9a022b8b7"
    }
  }
  capi_operator = {
    # Helm checks no archive against a repository's index, so the module checks this chart's SHA-256 itself.
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-operator
    chart        = "v0.30.1"
    chart_sha256 = "4caf236c5f917a0b68c79fbff6d1be5f735c7d119d970be2d3feb69e1ed8d51f"
    # renovate: datasource=docker depName=registry.k8s.io/capi-operator/cluster-api-operator
    image = "v0.30.1@sha256:88e20168e29736275fb1fbd7982d584a06f036ffc7c0f3a6d205549cef5e861f"
  }

  provider_repositories = {
    cluster_api         = "kubernetes-sigs/cluster-api"
    rke2                = "rancher/cluster-api-provider-rke2"
    k3s                 = "k3s-io/cluster-api-k3s"
    capmox              = "ionos-cloud/cluster-api-provider-proxmox"
    ipam_in_cluster     = "kubernetes-sigs/cluster-api-ipam-provider-in-cluster"
    helm_addon          = "kubernetes-sigs/cluster-api-addon-provider-helm"
    talos_bootstrap     = "kubehenge/cluster-api-bootstrap-provider-talos"
    talos_control_plane = "kubehenge/cluster-api-control-plane-provider-talos"
  }

  tested_manifests = {
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.0/metadata.yaml" = "82a36f78f0e16b547b23de41e2bceb0e8349de5188ec9eb5f7780b5d8cb5177d"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.0/core-components.yaml" = "fe6bc7720ec035bfd3ce5a3daa156e4a9a28a47721856ca6a190a6edadb30a5b"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.0/bootstrap-components.yaml" = "6ff55d1c56f0f1fafdcfebbef129209adf52e345cd1c118740808c3215986bf4"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.0/control-plane-components.yaml" = "ec07568859e5a599213cef8108eb3967c3fb3613304a9b76d43936fdf8e10b6f"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/metadata.yaml" = "dc75670ce2d929e00c1b6cf1f2f91e0ad7c0e9b4637df101b2bb884ef8c74e0d"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/bootstrap-components.yaml" = "813ab545174c8340afb89ee4dc99a89494771f57c2fca210bb03c95f13e7c6ae"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/control-plane-components.yaml" = "e9886366036adc66a4ddb84b0b40724e256769d42de445e7359ad0bc4607abf7"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.5.1/metadata.yaml" = "c53705b9d79ab9fc70c95b19cd4104bc07a65305e4c8f752ca42153c84225cb6"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.5.1/bootstrap-components.yaml" = "10dd7028c7ceb4a4e82ceba015a0720f1aec1801686aba3856220a7324e84aed"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.5.1/control-plane-components.yaml" = "0bc90f349c46f3c11f8451082d4433f8b71c0569eb21d4f1a7923725b09549e9"
    # renovate: datasource=github-release-attachments depName=ionos-cloud/cluster-api-provider-proxmox
    "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.2/metadata.yaml" = "df2916a79503ac053f6a9866a8de025e780e24d6d472f00f59f84898b5a1c572"
    # renovate: datasource=github-release-attachments depName=ionos-cloud/cluster-api-provider-proxmox
    "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.2/infrastructure-components.yaml" = "6817322435b42cfda07a8f94006bacb709afb83445ce24545af253c7904755d8"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-ipam-provider-in-cluster
    "kubernetes-sigs/cluster-api-ipam-provider-in-cluster/releases/download/v1.1.1/metadata.yaml" = "eb280ab315f478324973a7b65739a655d57e3c22a1356efd9f5127534d3502b7"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-ipam-provider-in-cluster
    "kubernetes-sigs/cluster-api-ipam-provider-in-cluster/releases/download/v1.1.1/ipam-components.yaml" = "8a0656a39d9e85ee07219702254669b7e543d09957e86315f3d20b4bf6aebfa5"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-addon-provider-helm
    "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.6/metadata.yaml" = "d50a44ee0db2f0368699d15ff011b9b5a61d9969483de1c4f6e4e6046390530f"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api-addon-provider-helm
    "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.6/addon-components.yaml" = "d3d6d5e15074407f586066a8b0226b717fcaf7de4bf72ebe357ccb37b8482de5"
    # renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-bootstrap-provider-talos
    "kubehenge/cluster-api-bootstrap-provider-talos/releases/download/v0.7.0/metadata.yaml" = "d5774698bf60bd884217a24870366979b5c2ba9dc90fb1bf94e5edc13a7fe152"
    # renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-bootstrap-provider-talos
    "kubehenge/cluster-api-bootstrap-provider-talos/releases/download/v0.7.0/bootstrap-components.yaml" = "0a46d57902fa63a9ad47d986f26596bd93c8a82b0ca6af8bc89753f9a65eabd8"
    # renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-control-plane-provider-talos
    "kubehenge/cluster-api-control-plane-provider-talos/releases/download/v0.6.0/metadata.yaml" = "12f69f607250e060f7dc0b52cb58aa606c33cab227aa876182baa45475ddf0e1"
    # renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-control-plane-provider-talos
    "kubehenge/cluster-api-control-plane-provider-talos/releases/download/v0.6.0/control-plane-components.yaml" = "806f88d687dd87862004aee1a557d8a7974df7bdb6bfb28f1f44e7ec7f1a2092"
  }

  tested_provider_images = {
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/cluster-api-controller
    "CoreProvider/cluster-api" = "registry.k8s.io/cluster-api/cluster-api-controller:v1.15.0@sha256:7cc145bbe00821bee6a710e29289bedf8f0dc567d2a2f4b57cc292bd81f181db"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/kubeadm-bootstrap-controller
    "BootstrapProvider/kubeadm" = "registry.k8s.io/cluster-api/kubeadm-bootstrap-controller:v1.15.0@sha256:e8c30db6bb4d097a6be3fe22020205ff6d57b96576ce16038a6eb1a4c20675a3"
    # renovate: datasource=docker depName=ghcr.io/rancher/cluster-api-provider-rke2-bootstrap
    "BootstrapProvider/rke2" = "ghcr.io/rancher/cluster-api-provider-rke2-bootstrap:v0.27.4@sha256:2d3e972dfa253f48a759c40d2fc5e6597c8d7d1ace77c40f73995cc5f1299dd9"
    # renovate: datasource=docker depName=ghcr.io/k3s-io/cluster-api-k3s/bootstrap-controller
    "BootstrapProvider/k3s" = "ghcr.io/k3s-io/cluster-api-k3s/bootstrap-controller:v0.5.1@sha256:6d561d932221751c6e714f87c062ac370dea4e3779be0759634d7c7fcfd29e34"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/kubeadm-control-plane-controller
    "ControlPlaneProvider/kubeadm" = "registry.k8s.io/cluster-api/kubeadm-control-plane-controller:v1.15.0@sha256:3d3626bbe5c23949638bb5698bf391e39a014057441e0421ee8102dc9f3b2349"
    # renovate: datasource=docker depName=ghcr.io/rancher/cluster-api-provider-rke2-controlplane
    "ControlPlaneProvider/rke2" = "ghcr.io/rancher/cluster-api-provider-rke2-controlplane:v0.27.4@sha256:394615b689481220389b5068d8ccc86bca0106a09dfe655be3ad7bc5d0e8c66d"
    # renovate: datasource=docker depName=ghcr.io/k3s-io/cluster-api-k3s/controlplane-controller
    "ControlPlaneProvider/k3s" = "ghcr.io/k3s-io/cluster-api-k3s/controlplane-controller:v0.5.1@sha256:181196bce741cfb1ed212860df5ebced152454602e0863f456dfacfe5f22b3aa"
    # renovate: datasource=docker depName=ghcr.io/ionos-cloud/cluster-api-provider-proxmox
    "InfrastructureProvider/proxmox" = "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.2@sha256:682df819bb9a3b42eb12b784e47a29044555cc4d98178c71e220d97a84183252"
    # renovate: datasource=docker depName=registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller
    "IPAMProvider/in-cluster" = "registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller:v1.1.1@sha256:49a4cc0c5d7cd8deef20105e71ce168407ddcaab612f5819947163bd4b66ff0b"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api-helm/cluster-api-helm-controller
    "AddonProvider/helm" = "registry.k8s.io/cluster-api-helm/cluster-api-helm-controller:v0.6.6@sha256:7723bae58324592304fea89fd6f46e4252dd9fe3b91a03ea9392819e87fe4164"
    # renovate: datasource=docker depName=ghcr.io/kubehenge/cluster-api-bootstrap-provider-talos
    "BootstrapProvider/talos" = "ghcr.io/kubehenge/cluster-api-bootstrap-provider-talos:v0.7.0@sha256:bda9e12fd1050afa0cffac31b53ed37c58b3a3fe23438ff9ab6cdedde41c170d"
    # renovate: datasource=docker depName=ghcr.io/kubehenge/cluster-api-control-plane-provider-talos
    "ControlPlaneProvider/talos" = "ghcr.io/kubehenge/cluster-api-control-plane-provider-talos:v0.6.0@sha256:fdd30ae41424e6f36b30c5aa4ab13f46bf159050b365ed2d0194c053523c7bd2"
  }

  # scripts/capmox-patches fixes capmox: Proxmox VE 9.2.31 and later report a taken VM ID as "guest ID
  # is already in use", which go-proxmox does not match. It applies only while capmox is at `release`.
  capmox_build = {
    upstream   = "ionos-cloud/cluster-api-provider-proxmox"
    package    = "./cmd"
    release    = "v0.9.2"
    commit     = "0691ffd179cef609cad6f26fc3beed82927f30a3"
    go         = "go1.26.12"
    base_image = "gcr.io/distroless/static:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3"
    image      = "ghcr.io/kubehenge/cluster-api-provider-proxmox@sha256:5ed751df4c85e43dc1ea57ee48971b0819c0c8ccf918e407d94e57b283509e48"
    tests      = "./pkg/proxmox/goproxmox/ ./internal/service/vmservice/"
  }

  # When the provider's cache lags it creates a second HelmReleaseProxy, and every reconcile then fails.
  # scripts/helm-addon-patches waits for the cache. It applies only while the provider is at `release`.
  helm_addon_build = {
    upstream   = "kubernetes-sigs/cluster-api-addon-provider-helm"
    package    = "."
    release    = "v0.6.6"
    commit     = "5fc90df594c01b441c1e67f776251a15bd2e1374"
    go         = "go1.26.12"
    base_image = "gcr.io/distroless/static:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3"
    image      = "ghcr.io/kubehenge/cluster-api-addon-provider-helm@sha256:f2fb36fc8e40ce61ebd709890c9abdd3101b4f381060bca91853fb7169cfff43"
  }

  # Proxmox VE refuses to remove a drive from a protected VM, so scripts/proxmox-csi-patches lifts the
  # protection for each detach. It applies only while the workload clusters pin the controller at `release`.
  proxmox_csi_build = {
    upstream   = "sergelogvinov/proxmox-csi-plugin"
    package    = "./cmd/controller"
    release    = "v0.20.0"
    commit     = "a7aacee7a2144a43be08503068fe0b9caf3d0b4e"
    go         = "go1.26.12"
    base_image = "gcr.io/distroless/static:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3"
    image      = "ghcr.io/kubehenge/proxmox-csi-controller@sha256:b9db806b6be119628f05c7c46aa27b9b133543a44345da3ffee60519e34e86c5"
    # They build on Linux only.
    tests = "./pkg/csi/"
  }
}
