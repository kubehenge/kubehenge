terraform {
  required_version = ">= 1.11"

  required_providers {
    proxmox = {
      source  = "bpg/proxmox"
      version = "~> 0.127"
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
    talos = "v1.14.9"
    # renovate: datasource=github-releases depName=kubernetes/kubernetes
    kubernetes = "v1.37.4"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api
    cluster_api = "v1.15.1"
    # renovate: datasource=github-releases depName=ionos-cloud/cluster-api-provider-proxmox
    capmox = "v0.9.2"
    # renovate: datasource=github-releases depName=rancher/cluster-api-provider-rke2
    rke2 = "v0.27.4"
    # renovate: datasource=github-releases depName=k3s-io/cluster-api-k3s
    k3s = "v0.6.0"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api-ipam-provider-in-cluster
    ipam_in_cluster = "v1.1.1"
    # renovate: datasource=github-releases depName=kubernetes-sigs/cluster-api-addon-provider-helm
    helm_addon = "v0.6.6"
    # renovate: datasource=github-releases depName=kubehenge/cluster-api-bootstrap-provider-talos
    talos_bootstrap = "v0.7.0"
    # renovate: datasource=github-releases depName=kubehenge/cluster-api-control-plane-provider-talos
    talos_control_plane = "v0.6.1"
  }

  cert_manager = {
    # renovate: datasource=docker depName=quay.io/jetstack/charts/cert-manager
    chart = "v1.22.0@sha256:dbc23aaa355e78f3c7e0d4d0fdeb677935bcd5d999b02675d05ee57a7c134016"
    images = {
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-controller
      controller = "v1.22.0@sha256:cf1702d844d598bb53e8a4dd4effe4f841b3794859283f82fb8f450dd0e46802"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-webhook
      webhook = "v1.22.0@sha256:22153db422d5069ee492b77d62891e4b8b9ab9dd11f18eaee0ff24d4af89ee5b"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-cainjector
      cainjector = "v1.22.0@sha256:bdadc8b553f396f148ad62586b573f8faf47a1e4fc4891114374e1ac387aa7ca"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-startupapicheck
      startupapicheck = "v1.22.0@sha256:311055fc234654f6a1fa2d2ab3056e4e50c78bd5bad8874122da53ff19cb151b"
      # renovate: datasource=docker depName=quay.io/jetstack/cert-manager-acmesolver
      acmesolver = "v1.22.0@sha256:e2ee200a9dbff9adc03965c64177513412deae42f7a5b838f75567b58c5b9cbb"
    }
  }
  capi_operator = {
    # Upstream publishes the chart only as a release asset and in a Helm repository,
    # and Helm checks no archive against that index, so its SHA-256 is pinned.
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
    "kubernetes-sigs/cluster-api/releases/download/v1.15.1/metadata.yaml" = "82a36f78f0e16b547b23de41e2bceb0e8349de5188ec9eb5f7780b5d8cb5177d"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.1/core-components.yaml" = "5e071a7813d8243614c34ff5d060d95b844edc20703b356696d175350c488966"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.1/bootstrap-components.yaml" = "5a8fc5d650ade99232f05e8613652dd3c49880328e86bcd4c986dd8196487d3d"
    # renovate: datasource=github-release-attachments depName=kubernetes-sigs/cluster-api
    "kubernetes-sigs/cluster-api/releases/download/v1.15.1/control-plane-components.yaml" = "9967f212812a55d444c3109e7ab44bb8649c06dc77236ba061c59840e74d09b1"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/metadata.yaml" = "dc75670ce2d929e00c1b6cf1f2f91e0ad7c0e9b4637df101b2bb884ef8c74e0d"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/bootstrap-components.yaml" = "813ab545174c8340afb89ee4dc99a89494771f57c2fca210bb03c95f13e7c6ae"
    # renovate: datasource=github-release-attachments depName=rancher/cluster-api-provider-rke2
    "rancher/cluster-api-provider-rke2/releases/download/v0.27.4/control-plane-components.yaml" = "e9886366036adc66a4ddb84b0b40724e256769d42de445e7359ad0bc4607abf7"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.6.0/metadata.yaml" = "d38c1c15c445dc22b67b8ff035eea69372d124e3ea2131039d68ce7f67276eef"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.6.0/bootstrap-components.yaml" = "1c01bc9e2387e21bf36ed7009c2ec17833a3df3afa81f79658fa03f8388ed702"
    # renovate: datasource=github-release-attachments depName=k3s-io/cluster-api-k3s
    "k3s-io/cluster-api-k3s/releases/download/v0.6.0/control-plane-components.yaml" = "6f5663334c8aeb4c6bf89b9b4290f8c6fa2c038268a47e9f13a99336c8783624"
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
    "kubehenge/cluster-api-control-plane-provider-talos/releases/download/v0.6.1/metadata.yaml" = "12f69f607250e060f7dc0b52cb58aa606c33cab227aa876182baa45475ddf0e1"
    # renovate: datasource=github-release-attachments depName=kubehenge/cluster-api-control-plane-provider-talos
    "kubehenge/cluster-api-control-plane-provider-talos/releases/download/v0.6.1/control-plane-components.yaml" = "94f68dbec9d158b27bdff48f3bd5f5bc2a98f5db5e970117b3322dafe9055797"
  }

  tested_provider_images = {
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/cluster-api-controller
    "CoreProvider/cluster-api" = "registry.k8s.io/cluster-api/cluster-api-controller:v1.15.1@sha256:ce29836df2f118b7f5662fe3774aaec63dd247a0bf949a8c14e3ee4f0a8d2a23"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/kubeadm-bootstrap-controller
    "BootstrapProvider/kubeadm" = "registry.k8s.io/cluster-api/kubeadm-bootstrap-controller:v1.15.1@sha256:1fc575e7c4fe13800b192ea6f20c5dd957473e6a977a509a6d4833dffa9fcd30"
    # renovate: datasource=docker depName=ghcr.io/rancher/cluster-api-provider-rke2-bootstrap
    "BootstrapProvider/rke2" = "ghcr.io/rancher/cluster-api-provider-rke2-bootstrap:v0.27.4@sha256:2d3e972dfa253f48a759c40d2fc5e6597c8d7d1ace77c40f73995cc5f1299dd9"
    # renovate: datasource=docker depName=ghcr.io/k3s-io/cluster-api-k3s/bootstrap-controller
    "BootstrapProvider/k3s" = "ghcr.io/k3s-io/cluster-api-k3s/bootstrap-controller:v0.6.0@sha256:1f492155aefaf13285ac86ae9e899b5cf0f1c378fc892383d6910a63f7679279"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api/kubeadm-control-plane-controller
    "ControlPlaneProvider/kubeadm" = "registry.k8s.io/cluster-api/kubeadm-control-plane-controller:v1.15.1@sha256:84959598f053d479789d7c3b21ce3f16d8bd1730c4f74f5a8289bfba73cc43e2"
    # renovate: datasource=docker depName=ghcr.io/rancher/cluster-api-provider-rke2-controlplane
    "ControlPlaneProvider/rke2" = "ghcr.io/rancher/cluster-api-provider-rke2-controlplane:v0.27.4@sha256:394615b689481220389b5068d8ccc86bca0106a09dfe655be3ad7bc5d0e8c66d"
    # renovate: datasource=docker depName=ghcr.io/k3s-io/cluster-api-k3s/controlplane-controller
    "ControlPlaneProvider/k3s" = "ghcr.io/k3s-io/cluster-api-k3s/controlplane-controller:v0.6.0@sha256:97e92c897f2fc3e74919eb40ea1bca8c52126de9cfb4421f13d711ed5d4d733e"
    # renovate: datasource=docker depName=ghcr.io/ionos-cloud/cluster-api-provider-proxmox
    "InfrastructureProvider/proxmox" = "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.2@sha256:682df819bb9a3b42eb12b784e47a29044555cc4d98178c71e220d97a84183252"
    # renovate: datasource=docker depName=registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller
    "IPAMProvider/in-cluster" = "registry.k8s.io/capi-ipam-ic/cluster-api-ipam-in-cluster-controller:v1.1.1@sha256:49a4cc0c5d7cd8deef20105e71ce168407ddcaab612f5819947163bd4b66ff0b"
    # renovate: datasource=docker depName=registry.k8s.io/cluster-api-helm/cluster-api-helm-controller
    "AddonProvider/helm" = "registry.k8s.io/cluster-api-helm/cluster-api-helm-controller:v0.6.6@sha256:7723bae58324592304fea89fd6f46e4252dd9fe3b91a03ea9392819e87fe4164"
    # renovate: datasource=docker depName=ghcr.io/kubehenge/cluster-api-bootstrap-provider-talos
    "BootstrapProvider/talos" = "ghcr.io/kubehenge/cluster-api-bootstrap-provider-talos:v0.7.0@sha256:bda9e12fd1050afa0cffac31b53ed37c58b3a3fe23438ff9ab6cdedde41c170d"
    # renovate: datasource=docker depName=ghcr.io/kubehenge/cluster-api-control-plane-provider-talos
    "ControlPlaneProvider/talos" = "ghcr.io/kubehenge/cluster-api-control-plane-provider-talos:v0.6.1@sha256:37d679caf83e46668eb076cbdf5fef5303f83a070cc4e698225fe937a7d15d00"
  }

  # scripts/capmox-patches fixes capmox: Proxmox VE 9.2.31 and later report a taken VM ID as
  # "guest ID is already in use", which go-proxmox does not match.
  capmox_build = {
    upstream   = "ionos-cloud/cluster-api-provider-proxmox"
    package    = "./cmd"
    release    = "v0.9.2"
    commit     = "0691ffd179cef609cad6f26fc3beed82927f30a3"
    go         = "go1.26.12"
    base_image = "gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5"
    image      = "ghcr.io/kubehenge/cluster-api-provider-proxmox@sha256:749066dae65ab9209cd2c205031eae5f5731a007c740f46e6d3cb8132cdd8355"
    tests      = "./pkg/proxmox/goproxmox/ ./internal/service/vmservice/ ./internal/inject/"
  }

  # The digest after @ pins the chart, for OCI and HTTP repositories alike (scripts/helm-addon-patches).
  helm_addon_build = {
    upstream   = "kubernetes-sigs/cluster-api-addon-provider-helm"
    package    = "."
    release    = "v0.6.6"
    commit     = "5fc90df594c01b441c1e67f776251a15bd2e1374"
    go         = "go1.26.12"
    base_image = "gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5"
    image      = "ghcr.io/kubehenge/cluster-api-addon-provider-helm@sha256:0edf6f7b0c41cfed38a5df33791bcba218a2443ca1a99bea61efccf2f748245e"
  }

  # Proxmox VE refuses to remove a drive from a protected VM, so scripts/proxmox-csi-patches lifts
  # the protection for each detach.
  proxmox_csi_build = {
    upstream   = "sergelogvinov/proxmox-csi-plugin"
    package    = "./cmd/controller"
    release    = "v0.23.0"
    commit     = "36a0a42bbea2779135a8074113e6d065111a8721"
    go         = "go1.27.5"
    base_image = "gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5"
    image      = "ghcr.io/kubehenge/proxmox-csi-controller@sha256:91e88e8e16fd9576e5c12adfb4a3468a636816a3fbdf1b067ae67ce86d1eb330"
    # These tests build on Linux only.
    tests = "./pkg/csi/"
  }
}
