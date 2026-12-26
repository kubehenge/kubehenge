run "no_chart_mirrors_leaves_charts_direct" {
  command = plan

  assert {
    condition     = !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "chartMirrors") && !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), "kubehenge-proxy-addon")
    error_message = "without chart mirrors the controller is told none and the Add-on Provider for Helm gets no Secret"
  }
}

run "chart_mirrors_reach_the_controller_and_the_helm_provider" {
  command = plan

  variables {
    chart_repositories = {
      mirrors = {
        "ghcr.io"        = "oci://registry.example.org/ghcr"
        "docs.tigera.io" = "https://charts.example.org/tigera"
      }
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).chartMirrors == { "ghcr.io" = "oci://registry.example.org/ghcr", "docs.tigera.io" = "https://charts.example.org/tigera" }
    error_message = "the controller is told every mirror by its repository host"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      length(p.spec.deployment.containers[0].env) == 1 &&
      p.spec.deployment.containers[0].env[0].name == "SSL_CERT_FILE" &&
      strcontains(p.spec.patches[2].patch, "\"secretName\": \"kubehenge-proxy-addon\"")
    )])
    error_message = "the Add-on Provider for Helm trusts the mirrors' authority from the Secret beside it, with no proxy variables"
  }

  assert {
    condition     = strcontains(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"], "MIIB") && !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data), "NO_PROXY")
    error_message = "the Secret holds the authority and no proxy setting"
  }
}

run "no_release_mirror_leaves_releases_on_github" {
  command = plan

  assert {
    condition     = !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "releaseMirror")
    error_message = "without a release mirror the controller is told none"
  }
}

run "release_mirror_reaches_the_controller" {
  command = plan

  variables {
    release_mirror = {
      url       = "https://mirror.example.org/github"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).releaseMirror == { url = "https://mirror.example.org/github", caBundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----" }
    error_message = "the controller is told the release mirror and its authority"
  }
}

run "site_ca_and_time_zone_reach_the_controller" {
  command = plan

  variables {
    site_ca   = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
    time_zone = "Europe/Zurich"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).siteCA == "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n" && yamldecode(helm_release.kubehenge.values[0]).timeZone == "Europe/Zurich"
    error_message = "the chart is given the site CA and the site time zone"
  }
}

run "no_site_ca_leaves_the_chart_without_one" {
  command = plan

  assert {
    condition     = !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "siteCA") && !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "timeZone")
    error_message = "without a site CA or time zone the chart gets neither"
  }
}

run "workload_vm_id_range_reaches_the_chart" {
  command = plan

  variables {
    workload_vm_id_range = { start = 10000, end = 10999 }
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).vmIDRange.start == 10000 && yamldecode(helm_release.kubehenge.values[0]).vmIDRange.end == 10999
    error_message = "the chart is given the workload VM ID range"
  }
}

run "no_workload_vm_id_range_leaves_the_chart_without_one" {
  command = plan

  assert {
    condition     = !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "vmIDRange")
    error_message = "without a workload VM ID range the chart gets none"
  }
}

run "workload_vm_id_range_refuses_start_above_end" {
  command = plan

  variables {
    workload_vm_id_range = { start = 2000, end = 1000 }
  }

  expect_failures = [var.workload_vm_id_range]
}

run "workload_vm_id_range_refuses_ids_outside_proxmox_ve_limits" {
  command = plan

  variables {
    workload_vm_id_range = { start = 99, end = 1000 }
  }

  expect_failures = [var.workload_vm_id_range]
}

run "site_ca_refuses_text_that_is_no_certificate" {
  command = plan

  variables {
    site_ca = "hello"
  }

  expect_failures = [var.site_ca]
}

run "time_zone_refuses_a_name_with_spaces" {
  command = plan

  variables {
    time_zone = "Mars Olympus"
  }

  expect_failures = [var.time_zone]
}

run "time_zone_refuses_local" {
  command = plan

  variables {
    time_zone = "Local"
  }

  expect_failures = [var.time_zone]
}

run "release_mirror_refuses_an_authority_for_plain_http" {
  command = plan

  variables {
    release_mirror = {
      url       = "http://mirror.example.org/github"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    }
  }

  expect_failures = [var.release_mirror]
}

run "release_mirror_refuses_a_trailing_slash" {
  command = plan

  variables {
    release_mirror = { url = "https://mirror.example.org/" }
  }

  expect_failures = [var.release_mirror]
}

run "chart_mirror_authority_joins_the_proxy_authority" {
  command = plan

  variables {
    proxy = {
      url       = "https://proxy.example.com"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----"
    }
    chart_repositories = {
      mirrors   = { "ghcr.io" = "oci://registry.example.org/ghcr" }
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIRRORCA\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition     = strcontains(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"], "PROXYCA") && strcontains(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"], "MIRRORCA")
    error_message = "the Add-on Provider for Helm trusts the proxy's authority and the mirrors' alike"
  }
}

run "rejects_a_mirror_that_is_no_address" {
  command = plan

  variables {
    chart_repositories = {
      mirrors = { "ghcr.io" = "registry.example.org/ghcr" }
    }
  }

  expect_failures = [var.chart_repositories]
}

run "rejects_a_mirror_of_a_host_no_chart_uses" {
  command = plan

  variables {
    chart_repositories = {
      mirrors = { "registry.k8s.io" = "oci://registry.example.org/k8s" }
    }
  }

  expect_failures = [helm_release.kubehenge]
}

run "rejects_a_mirror_of_the_other_kind" {
  command = plan

  variables {
    chart_repositories = {
      mirrors = { "ghcr.io" = "https://charts.example.org/ghcr" }
    }
  }

  expect_failures = [helm_release.kubehenge]
}

run "rejects_a_mirror_authority_without_mirrors" {
  command = plan

  variables {
    chart_repositories = {
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
    }
  }

  expect_failures = [var.chart_repositories]
}

mock_provider "proxmox" {
  mock_resource "proxmox_user_token" {
    defaults = {
      id    = "kubehenge-cluster-api@pve!capmox"
      value = "kubehenge-cluster-api@pve!capmox=00000000-0000-0000-0000-000000000000"
    }
  }
  mock_resource "proxmox_download_file" {
    defaults = {
      id = "local:import/talos-v1.14.4-ce4c980550dd-nocloud-amd64.qcow2"
    }
  }
}

mock_provider "talos" {
  mock_resource "talos_image_factory_schematic" {
    defaults = {
      id = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
    }
  }
  mock_data "talos_image_factory_urls" {
    defaults = {
      urls = {
        disk_image            = "https://factory.talos.dev/image/ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515/v1.14.4/nocloud-amd64.qcow2"
        installer             = "factory.talos.dev/nocloud-installer/ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515:v1.14.4"
        disk_image_secureboot = ""
        initramfs             = ""
        installer_secureboot  = ""
        iso                   = ""
        iso_secureboot        = ""
        kernel                = ""
        kernel_command_line   = ""
        pxe                   = ""
        uki                   = ""
      }
    }
  }
}

mock_provider "helm" {}

variables {
  proxmox_endpoint       = "https://pve.example.org:8006"
  proxmox_api_token      = "root@pam!test=secret"
  proxmox_ca_certificate = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
  proxmox_nodes          = ["pve1", "pve2"]
  node_addresses         = ["192.0.2.11/24", "192.0.2.12/24", "192.0.2.13/24"]
  api_address            = "192.0.2.10"
  gateway                = "192.0.2.1"
  dns_servers            = ["192.0.2.1"]
  workload_datastores    = ["local-lvm", "ceph"]
  workload_bridges       = ["vmbr0", "vmbr1"]
  # A checkout's chart names no controller image; a release's names its own.
  controller_image = "ghcr.io/kubehenge/kubehenge@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
}

# A mocked provider keeps no computed value (vm_id) between runs, so these tests cannot show that a
# changed range leaves a VM alone. That holds because the range is provider configuration and
# vm_id is computed and unset in the module.
run "vm_id_range_is_accepted" {
  command = plan

  variables {
    vm_id_range = {
      start = 1500
      end   = 2000
    }
  }
}

run "nodes" {
  command = apply

  assert {
    condition     = [for vm in proxmox_virtual_environment_vm.node : vm.name] == ["kubehenge-cp-0", "kubehenge-cp-1", "kubehenge-cp-2"]
    error_message = "control-plane VMs are not named <cluster>-cp-<index>"
  }

  assert {
    condition     = [for vm in proxmox_virtual_environment_vm.node : vm.node_name] == ["pve1", "pve2", "pve1"]
    error_message = "the VMs take the nodes in turn"
  }

  assert {
    condition     = keys(proxmox_download_file.talos) == ["pve1", "pve2"] && alltrue([for vm in proxmox_virtual_environment_vm.node : vm.migrate])
    error_message = "every node gets the Talos image, and a VM moved to another node migrates there"
  }

  assert {
    condition = (
      yamldecode(helm_release.kubehenge.values[0]).clusters.storages == ["local-lvm", "ceph"] &&
      yamldecode(helm_release.kubehenge.values[0]).clusters.bridges == ["vmbr0", "vmbr1"] &&
      yamldecode(helm_release.kubehenge.values[0]).clusters.bridgePaths == ["/sdn/zones/localnetwork/vmbr0", "/sdn/zones/localnetwork/vmbr1"]
    )
    error_message = "the ClusterClasses must know the storages and bridges clusters may use"
  }

  assert {
    condition = (
      helm_release.cluster_api_operator.chart == "./charts/cluster-api-operator-${trimprefix(local.capi_operator.chart, "v")}.tgz" &&
      helm_release.cluster_api_operator.repository == null
    )
    error_message = "the Cluster API operator must come from the chart archive beside the module, which its SHA-256 checks, not a Helm repository"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.pool_id == "kubehenge-management"])
    error_message = "management VMs must sit in the management pool, out of Cluster API's reach"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.cpu[0].units == 200])
    error_message = "management VMs must weigh twice a default VM in the host's CPU scheduling"
  }

  # The provider reboots a VM for any change of its CPU or memory, every node at once.
  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.reboot_after_update == false])
    error_message = "a change of the management VMs' hardware must never reboot them"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.startup[0].order == 1 && vm.startup[0].up_delay == 90])
    error_message = "the management VMs must start first after a host reboot, and give their etcd members 90 seconds before the next guest"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.memory[0].dedicated == 4096 && vm.memory[0].floating == 4096])
    error_message = "without a minimum, each node keeps all its memory and still has a balloon device"
  }

  assert {
    condition     = output.api_endpoint == "https://192.0.2.10:6443"
    error_message = "the API endpoint must be the virtual IP"
  }

  assert {
    condition = (
      module.talos_node_0.drain_on_upgrade &&
      module.talos_node_1[0].drain_on_upgrade &&
      module.talos_node_2[0].drain_on_upgrade &&
      length(module.talos_node_3) == 0 &&
      length(module.talos_node_4) == 0
    )
    error_message = "three nodes need three chained Talos node modules, each draining before an upgrade"
  }
}

run "vm_id_range_refuses_start_at_end" {
  command = plan

  variables {
    vm_id_range = {
      start = 2000
      end   = 2000
    }
  }

  expect_failures = [var.vm_id_range]
}

run "vm_id_range_refuses_ids_below_100" {
  command = plan

  variables {
    vm_id_range = {
      start = 99
      end   = 2000
    }
  }

  expect_failures = [var.vm_id_range]
}

run "vm_id_range_refuses_ids_past_the_last_vm_id" {
  command = plan

  variables {
    vm_id_range = {
      start = 1000
      end   = 1000000001
    }
  }

  expect_failures = [var.vm_id_range]
}

run "vm_id_range_refuses_fractions" {
  command = plan

  variables {
    vm_id_range = {
      start = 1000.5
      end   = 2000
    }
  }

  expect_failures = [var.vm_id_range]
}

run "cluster_api_token_is_least_privilege" {
  # Reads what "nodes" applied, as do the runs up to the first with variables of its own.
  command = plan

  assert {
    condition = toset(keys(proxmox_acl.cluster_api)) == toset([
      "/ kubehenge-audit",
      "/nodes kubehenge-audit",
      "/pool/kubehenge kubehenge-cluster-api-vms",
      "/pool/kubehenge-templates kubehenge-cluster-api-templates",
      "/storage/local kubehenge-cluster-api-bootstrap",
      "/storage/local-lvm kubehenge-allocate-space",
      "/storage/ceph kubehenge-allocate-space",
      "/sdn/zones/localnetwork/vmbr0 kubehenge-cluster-api-network",
      "/sdn/zones/localnetwork/vmbr1 kubehenge-cluster-api-network",
    ])
    error_message = "the Cluster API token's ACLs differ from the least-privilege set"
  }

  assert {
    condition = (
      alltrue([for a in proxmox_acl.cluster_api : a.user_id == "kubehenge-cluster-api@pve"]) &&
      !proxmox_user_token.cluster_api.privileges_separation &&
      proxmox_virtual_environment_user.cluster_api.password == null
    )
    error_message = "the ACLs belong to a password-less user whose one token carries its privileges"
  }

  assert {
    condition     = proxmox_acl.cluster_api["/pool/kubehenge kubehenge-cluster-api-vms"].propagate && !proxmox_acl.cluster_api["/pool/kubehenge-templates kubehenge-cluster-api-templates"].propagate
    error_message = "the workload pool's ACL must reach the clusters' nested pools; the template pool's has nothing below it to reach"
  }

  assert {
    condition = (
      helm_release.cluster_api_providers.set_sensitive[0].name == "secrets.capmox-variables.data.PROXMOX_SECRET" &&
      helm_release.cluster_api_providers.set_sensitive[0].value == "00000000-0000-0000-0000-000000000000"
    )
    error_message = "capmox must get the token secret without the token ID"
  }
}

run "controller_and_clusters_are_least_privilege" {
  command = plan

  assert {
    condition = toset(keys(proxmox_acl.provisioner)) == toset([
      "/ kubehenge-audit",
      "/nodes kubehenge-audit",
      "/pool/kubehenge kubehenge-provisioner-pools",
      "/access/groups/kubehenge-clusters kubehenge-provisioner-users",
      "/access/groups/kubehenge-clusters-audit kubehenge-provisioner-users",
      "/access/realm/pve kubehenge-provisioner-realm",
      "/pool/kubehenge-templates kubehenge-templates-audit",
      "/storage/local-lvm kubehenge-cluster-storage",
      "/storage/ceph kubehenge-cluster-storage",
      "/sdn/zones/localnetwork/vmbr0 kubehenge-cluster-api-network",
      "/sdn/zones/localnetwork/vmbr1 kubehenge-cluster-api-network",
    ]) && proxmox_acl.provisioner["/pool/kubehenge kubehenge-provisioner-pools"].propagate
    error_message = "the controller's ACLs differ from the least-privilege set"
  }

  assert {
    condition     = proxmox_virtual_environment_role.templates_audit.privileges == toset(["VM.Audit"])
    error_message = "the controller may only see the templates"
  }

  assert {
    condition = (
      alltrue([for a in proxmox_acl.provisioner : a.user_id == "kubehenge-provisioner@pve"]) &&
      !proxmox_user_token.provisioner.privileges_separation &&
      proxmox_virtual_environment_user.provisioner.password == null
    )
    error_message = "the controller's ACLs belong to a password-less user whose one token carries its privileges"
  }

  assert {
    condition = (
      toset(keys(proxmox_acl.clusters)) == toset([
        "/storage/local-lvm kubehenge-cluster-storage",
        "/storage/ceph kubehenge-cluster-storage",
        "/nodes kubehenge-audit",
      ]) &&
      !contains(proxmox_virtual_environment_role.cluster_storage.privileges, "Datastore.Allocate") &&
      toset(proxmox_virtual_environment_role.cluster_vms.privileges) == toset(["VM.Audit", "VM.Clone", "VM.Config.Disk"])
    )
    error_message = "clusters may use space on the workload storages and configure and copy their own VMs' disks, nothing more"
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.cluster-api-variables.data.EXP_RUNTIME_SDK == "true" &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.kubehenge-proxmox.data["ca.crt"] == var.proxmox_ca_certificate &&
      contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox.data.token")
    )
    error_message = "the controller needs the Runtime SDK, its token kept out of the plain values, and the CA"
  }

  assert {
    condition = (
      can(regex("^[0-9a-f]{64}$", yamldecode(helm_release.kubehenge.values[0]).chartDigest)) &&
      can(regex("^[0-9a-f]{64}$", yamldecode(helm_release.cluster_api_providers.values[0]).chartDigest)) &&
      yamldecode(helm_release.kubehenge.values[0]).chartDigest != yamldecode(helm_release.cluster_api_providers.values[0]).chartDigest
    )
    error_message = "each release carries its own chart's digest, so a changed chart is upgraded"
  }

  assert {
    condition = { for k, v in yamldecode(helm_release.kubehenge.values[0]) : k => v if k != "chartDigest" } == {
      workloadPool = "kubehenge"
      providerNamespaces = {
        kubehenge-kubeadm = ["kubeadm-bootstrap-system", "kubeadm-control-plane-system"]
        kubehenge-rke2    = ["rke2-bootstrap-system", "rke2-control-plane-system"]
        kubehenge-k3s     = ["k3s-bootstrap-system", "k3s-control-plane-system"]
        kubehenge-talos   = ["talos-bootstrap-system", "talos-control-plane-system"]
      }
      # Talos workload clusters require the signatures the management cluster's nodes do, but for
      # those of the providers only the management cluster runs.
      talos = { imageSignatures = [
        { image = "factory.talos.dev/*", keyless = { issuer = "https://accounts.google.com", subject = "image-factory-signing@talos-production.iam.gserviceaccount.com" } },
        { image = "ghcr.io/siderolabs/*", keyless = { issuer = "https://accounts.google.com", subjectRegex = "^(releasemgr-svc@talos-production\\.iam\\.gserviceaccount\\.com|[^@]+@siderolabs\\.com)$" } },
        { image = "registry.k8s.io/*", keyless = { issuer = "https://accounts.google.com", subjectRegex = "^(krel-trust|promoter-summaries)@k8s-releng-prod\\.iam\\.gserviceaccount\\.com$" } },
      ] }
      watch     = { stallMinutes = 20 }
      interface = { extraNamespaces = [], offerHARules = false, headlampSignIn = false, headlampActions = false, apiAuditLog = false }
      clusters  = { storages = ["local-lvm", "ceph"], bridges = ["vmbr0", "vmbr1"], bridgePaths = ["/sdn/zones/localnetwork/vmbr0", "/sdn/zones/localnetwork/vmbr1"] }
      proxmox = {
        url              = "https://pve.example.org:8006"
        fallbackUrls     = []
        insecure         = false
        secret           = "kubehenge-proxmox"
        capmoxSecret     = "proxmox-infrastructure-system/capmox-variables"
        trustHash        = local.controller_trust_hash
        bootstrapStorage = "local"
        clusterGroup     = "kubehenge-clusters"
        clusterRole      = "kubehenge-cluster-vms"
        ha               = false
        etcdRestore      = false
        bootLogs         = true
        datastoreAllocate = {
          role               = ""
          managementStorages = ["local-lvm", "local"]
        }
        sysAuditGroup = "kubehenge-clusters-audit"
      }
      templateRefresh = {
        enabled        = true
        weekday        = "Sun"
        time           = "01:00"
        timeZone       = "UTC"
        soakHours      = 24
        secret         = "kubehenge-template-builder"
        node           = "pve1"
        storage        = "local-lvm"
        importStorage  = "local"
        isoStorage     = "local"
        pool           = "kubehenge-templates"
        creatorBuilds  = false
        kubeadmPatches = true
      }
      clusterOIDC        = []
      backupTargets      = []
      image              = "ghcr.io/kubehenge/kubehenge@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
      managementEndpoint = "https://192.0.2.10:6443"
      # Every workload cluster's firewall accepts these.
      managementAddresses = ["192.0.2.11", "192.0.2.12", "192.0.2.13"]
      managementNetwork = {
        bridge = var.bridge
        vlan   = 0
        nodes  = { "192.0.2.11" = "kubehenge-cp-0", "192.0.2.12" = "kubehenge-cp-1", "192.0.2.13" = "kubehenge-cp-2" }
      }
    }
    error_message = "the Kubehenge chart's values differ"
  }

  assert {
    condition = (
      toset(keys(proxmox_acl.template_builder)) == toset([
        "/ kubehenge-audit",
        "/nodes kubehenge-audit",
        "/nodes/pve1 kubehenge-template-builder-network",
        "/pool/kubehenge-templates kubehenge-template-builder-vms",
        "/storage/local kubehenge-template-builder-files",
        "/storage/local-lvm kubehenge-cluster-storage",
      ]) &&
      alltrue([for a in proxmox_acl.template_builder : a.user_id == "kubehenge-template-builder@pve"]) &&
      proxmox_virtual_environment_user.template_builder[0].password == null &&
      !proxmox_user_token.template_builder[0].privileges_separation &&
      toset(proxmox_virtual_environment_role.template_builder_network[0].privileges) == toset(["Sys.AccessNetwork", "Sys.Audit"]) &&
      !contains(proxmox_virtual_environment_role.template_builder_vms[0].privileges, "VM.Clone")
    )
    error_message = "the template builder's ACLs differ from the least-privilege set"
  }

  assert {
    condition     = contains(proxmox_virtual_environment_role.template_builder_vms[0].privileges, "Pool.Audit")
    error_message = "the template builder cannot see which VMs are in its pool without Pool.Audit there"
  }

  assert {
    condition = (
      contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-template-builder.data.token") &&
      contains(output.proxmox_objects.users, "kubehenge-template-builder@pve")
    )
    error_message = "the template refresh gets its own token, kept out of the plain values, and a destroy is checked for its user"
  }

  assert {
    condition     = yamldecode(helm_release.cluster_api_providers.values[0]).image == yamldecode(helm_release.kubehenge.values[0]).image
    error_message = "the providers' hooks run the controller's image"
  }

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "RegistryMirrorConfig")
    error_message = "no registry mirror unless one is asked for"
  }

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "TrustedRootsConfig")
    error_message = "without a site CA or proxy the management nodes trust only the public authorities"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).kubeNetworkPoliciesEnabled
      if try(yamldecode(d).kind, "") == "KubeFlannelCNIConfig"
    ] == [true]
    error_message = "the management cluster must enforce NetworkPolicies"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : [
        for r in yamldecode(d).rules : [r.image, r.keyless.issuer, try(r.keyless.subject, r.keyless.subjectRegex)]
      ] if try(yamldecode(d).kind, "") == "ImageVerificationConfig"
      ] == [[
        ["factory.talos.dev/*", "https://accounts.google.com", "image-factory-signing@talos-production.iam.gserviceaccount.com"],
        ["ghcr.io/siderolabs/*", "https://accounts.google.com", "^(releasemgr-svc@talos-production\\.iam\\.gserviceaccount\\.com|[^@]+@siderolabs\\.com)$"],
        ["registry.k8s.io/*", "https://accounts.google.com", "^(krel-trust|promoter-summaries)@k8s-releng-prod\\.iam\\.gserviceaccount\\.com$"],
        ["ghcr.io/kubehenge/cluster-api-bootstrap-provider-talos", "https://token.actions.githubusercontent.com", "^https://github\\.com/kubehenge/cluster-api-bootstrap-provider-talos/\\.github/workflows/release\\.yaml@refs/tags/v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.]+)?$"],
        ["ghcr.io/kubehenge/cluster-api-control-plane-provider-talos", "https://token.actions.githubusercontent.com", "^https://github\\.com/kubehenge/cluster-api-control-plane-provider-talos/\\.github/workflows/release\\.yaml@refs/tags/v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.]+)?$"],
    ]]
    error_message = "Talos must pull the Image Factory's, Sidero's and Kubernetes' images, and the Talos providers' from Kubehenge's forks, only with their publishers' signatures"
  }

  assert {
    condition = (
      length(proxmox_acl.ha) == 0 && length(proxmox_user_token.ha) == 0 &&
      !contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox-ha.data.token") &&
      !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), "kubehenge-proxmox-ha")
    )
    error_message = "no HA token unless Proxmox VE HA is asked for"
  }

  assert {
    condition     = length(proxmox_virtual_environment_role.cluster_datastore) == 0
    error_message = "no cluster may hold Datastore.Allocate unless the administrator lets clusters choose it"
  }

  assert {
    condition = (
      length(proxmox_acl.etcd_restore) == 0 && length(proxmox_user_token.etcd_restore) == 0 &&
      !contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox-restore.data.token") &&
      !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), "kubehenge-proxmox-restore") &&
      !yamldecode(helm_release.kubehenge.values[0]).proxmox.etcdRestore
    )
    error_message = "no restore token unless restores through the guest agent are asked for"
  }
}

run "site_ca_reaches_the_management_nodes" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition = [
      # Whole separator lines only: "---\n" also ends the certificate's last line.
      for d in split("\n---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).certificates
      if try(yamldecode(d).kind, "") == "TrustedRootsConfig"
    ] == ["-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"]
    error_message = "the management nodes trust the site CA without a proxy"
  }
}

run "site_ca_beside_the_proxy_authority_on_the_management_nodes" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
    proxy = {
      url       = "https://proxy.example.com"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----"
    }
  }

  # Talos refuses two documents of one kind with the same name.
  assert {
    condition = [
      for d in split("\n---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).name
      if try(yamldecode(d).kind, "") == "TrustedRootsConfig"
    ] == ["kubehenge-proxy", "kubehenge-site"]
    error_message = "the management nodes trust the proxy's authority and the site CA under names of their own"
  }
}

run "cluster_sys_audit" {
  command = plan

  assert {
    condition = (
      proxmox_virtual_environment_group.clusters_audit[0].group_id == "kubehenge-clusters-audit" &&
      proxmox_acl.clusters_audit[0].group_id == "kubehenge-clusters-audit" &&
      proxmox_acl.clusters_audit[0].path == "/" && !proxmox_acl.clusters_audit[0].propagate &&
      proxmox_acl.clusters_audit[0].role_id == "kubehenge-audit" &&
      toset(proxmox_virtual_environment_role.audit.privileges) == toset(["Sys.Audit"])
    )
    error_message = "the group holds Sys.Audit on / alone, unpropagated"
  }

  assert {
    condition = (
      toset([for k, a in proxmox_acl.provisioner : k if startswith(a.path, "/access/groups/")]) == toset([
        "/access/groups/kubehenge-clusters kubehenge-provisioner-users",
        "/access/groups/kubehenge-clusters-audit kubehenge-provisioner-users",
      ]) &&
      !proxmox_acl.provisioner["/access/groups/kubehenge-clusters-audit kubehenge-provisioner-users"].propagate &&
      length([for k, a in proxmox_acl.provisioner : k if a.path == "/" && a.role_id != "kubehenge-audit"]) == 0
    )
    error_message = "the controller may change the group's members, and gains nothing on / itself"
  }

  assert {
    condition = (
      length([for k, a in proxmox_acl.clusters : k if a.path == "/"]) == 0 &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.sysAuditGroup == "kubehenge-clusters-audit"
    )
    error_message = "the clusters' group gets nothing more; the controller learns the group"
  }

  assert {
    condition     = contains(output.proxmox_objects.groups, "kubehenge-clusters-audit")
    error_message = "a destroy is checked for the group too"
  }
}

run "cluster_sys_audit_off" {
  command = plan

  variables {
    cluster_sys_audit = false
  }

  assert {
    condition = (
      length(proxmox_virtual_environment_group.clusters_audit) == 0 && length(proxmox_acl.clusters_audit) == 0 &&
      !contains(keys(proxmox_acl.provisioner), "/access/groups/kubehenge-clusters-audit kubehenge-provisioner-users") &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.sysAuditGroup == "" &&
      !contains(output.proxmox_objects.groups, "kubehenge-clusters-audit")
    )
    error_message = "switched off, no cluster may hold Sys.Audit on / and the controller may add no one to a group for it"
  }
}

run "node_boot_logs" {
  command = plan

  assert {
    condition = (
      contains(proxmox_virtual_environment_role.provisioner_pools.privileges, "VM.Config.Network") &&
      contains(proxmox_virtual_environment_role.provisioner_pools.privileges, "VM.GuestAgent.FileRead") &&
      contains(proxmox_virtual_environment_role.provisioner_pools.privileges, "VM.GuestAgent.Audit") &&
      length([for p in proxmox_virtual_environment_role.provisioner_pools.privileges : p if startswith(p, "VM.GuestAgent.") && !contains(["VM.GuestAgent.FileRead", "VM.GuestAgent.Audit"], p)]) == 0 &&
      proxmox_acl.provisioner["/pool/${var.workload_pool} kubehenge-provisioner-pools"].propagate &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.bootLogs
    )
    error_message = "by default the controller's token reads files through the guest agent in the workload pool, and nothing more of the agent's"
  }
}

run "node_boot_logs_off" {
  command = plan

  variables {
    node_boot_logs = false
  }

  assert {
    condition = (
      length([for p in proxmox_virtual_environment_role.provisioner_pools.privileges : p if startswith(p, "VM.GuestAgent.")]) == 0 &&
      !yamldecode(helm_release.kubehenge.values[0]).proxmox.bootLogs
    )
    error_message = "switched off, the controller's token holds no guest agent privilege and the controller reads no boot logs through it"
  }
}

run "etcd_restore" {
  command = plan

  variables {
    etcd_restore = true
  }

  assert {
    condition = (
      toset(proxmox_virtual_environment_role.etcd_restore[0].privileges) == toset(["VM.Audit", "VM.GuestAgent.Unrestricted"]) &&
      proxmox_acl.etcd_restore[0].path == "/pool/${var.workload_pool}" && proxmox_acl.etcd_restore[0].propagate &&
      proxmox_acl.etcd_restore[0].user_id == "kubehenge-etcd-restore@pve" &&
      proxmox_virtual_environment_user.etcd_restore[0].password == null &&
      !proxmox_user_token.etcd_restore[0].privileges_separation
    )
    error_message = "the restore token holds VM.Audit and VM.GuestAgent.Unrestricted on the workload pool alone, for a password-less user of its own"
  }

  assert {
    condition = (
      contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox-restore.data.token") &&
      !contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox.data.restore-token") &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.etcdRestore
    )
    error_message = "the restore token goes into a Secret of its own for the chart's token Jobs, not the controller's, kept out of the plain values"
  }

  assert {
    condition     = contains(output.proxmox_objects.users, "kubehenge-etcd-restore@pve") && contains(output.proxmox_objects.roles, "kubehenge-etcd-restore")
    error_message = "a destroy is checked for the restore user and role too"
  }
}

run "proxmox_ha" {
  command = plan

  variables {
    proxmox_ha = true
  }

  assert {
    condition = (
      toset(proxmox_virtual_environment_role.ha[0].privileges) == toset(["Sys.Audit", "Sys.Console"]) &&
      proxmox_acl.ha[0].path == "/" && !proxmox_acl.ha[0].propagate &&
      proxmox_acl.ha[0].user_id == "kubehenge-ha@pve" &&
      proxmox_virtual_environment_user.ha[0].password == null &&
      !proxmox_user_token.ha[0].privileges_separation
    )
    error_message = "the HA token holds Sys.Audit and Sys.Console on / alone, for a password-less user of its own"
  }

  assert {
    condition = (
      contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox-ha.data.token") &&
      !contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-proxmox.data.ha-token") &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.ha
    )
    error_message = "the HA token goes into a Secret of its own for the chart's token Jobs, not the controller's, kept out of the plain values"
  }

  assert {
    condition     = contains(output.proxmox_objects.users, "kubehenge-ha@pve") && contains(output.proxmox_objects.roles, "kubehenge-ha")
    error_message = "a destroy is checked for the HA user and role too"
  }
}

run "offer_ha_rules" {
  command = plan

  variables {
    offer_ha_rules = true
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).interface.offerHARules
    error_message = "the chart is told to offer the HA rules"
  }

  assert {
    condition = (
      length(proxmox_acl.ha) == 0 && length(proxmox_user_token.ha) == 0 &&
      !proxmox_acl.provisioner["/ kubehenge-audit"].propagate &&
      proxmox_acl.provisioner["/ kubehenge-audit"].user_id == "kubehenge-provisioner@pve" &&
      toset(proxmox_virtual_environment_role.audit.privileges) == toset(["Sys.Audit"])
    )
    error_message = "offering the HA rules asks for no token, and the controller's own holds Sys.Audit on / without propagation"
  }
}

run "cluster_datastore_allocate" {
  command = plan

  variables {
    cluster_datastore_allocate = true
    workload_datastores        = ["local-lvm", "ceph", "local"]
  }

  assert {
    condition = (
      toset(proxmox_virtual_environment_role.cluster_datastore[0].privileges) == toset(["Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.Audit"]) &&
      toset([for k, a in proxmox_acl.provisioner : k if a.role_id == "kubehenge-cluster-datastore"]) == toset(["/storage/ceph kubehenge-cluster-datastore"]) &&
      !proxmox_acl.provisioner["/storage/ceph kubehenge-cluster-datastore"].propagate
    )
    error_message = "the controller may grant Datastore.Allocate on the workload storages the management cluster does not use, and on no other"
  }

  assert {
    condition = (
      length([for k, a in proxmox_acl.clusters : k if a.role_id == "kubehenge-cluster-datastore"]) == 0 &&
      yamldecode(helm_release.kubehenge.values[0]).proxmox.datastoreAllocate == { role = "kubehenge-cluster-datastore", managementStorages = ["local-lvm", "local"] }
    )
    error_message = "the clusters' group gets nothing more; the controller learns the role and the management cluster's storages"
  }

  assert {
    condition     = contains(output.proxmox_objects.roles, "kubehenge-cluster-datastore")
    error_message = "a destroy is checked for the role too"
  }
}

run "template_refresh_on_dedicated_storages" {
  command = plan

  variables {
    template_refresh = {
      node             = "pve2"
      storage          = "ceph"
      import_datastore = "images"
      iso_datastore    = "seeds"
      creator_builds   = true
    }
  }

  assert {
    condition = toset(keys(proxmox_acl.template_builder)) == toset([
      "/ kubehenge-audit",
      "/nodes kubehenge-audit",
      "/nodes/pve2 kubehenge-template-builder-network",
      "/pool/kubehenge-templates kubehenge-template-builder-vms",
      "/storage/images kubehenge-template-builder-files",
      "/storage/seeds kubehenge-template-builder-files",
      "/storage/ceph kubehenge-cluster-storage",
    ])
    error_message = "full control goes to the import and ISO storages alone; the template disks' storage gets space"
  }

  assert {
    condition = (
      yamldecode(helm_release.kubehenge.values[0]).templateRefresh.node == "pve2" &&
      yamldecode(helm_release.kubehenge.values[0]).templateRefresh.creatorBuilds
    )
    error_message = "the chart builds with the node and creator builds asked for"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).proxmox.datastoreAllocate.managementStorages == ["local-lvm", "local", "images", "seeds"]
    error_message = "no cluster may hold Datastore.Allocate on the storages the builds download and upload to"
  }
}

run "template_refresh_on_one_storage" {
  command = plan

  variables {
    template_refresh = {
      storage          = "local"
      import_datastore = "local"
      iso_datastore    = "local"
    }
  }

  assert {
    condition = toset(keys(proxmox_acl.template_builder)) == toset([
      "/ kubehenge-audit",
      "/nodes kubehenge-audit",
      "/nodes/pve1 kubehenge-template-builder-network",
      "/pool/kubehenge-templates kubehenge-template-builder-vms",
      "/storage/local kubehenge-template-builder-files",
      "/storage/local kubehenge-cluster-storage",
    ])
    error_message = "a storage holding the images and the template disks gets space beside full control"
  }
}

run "no_local_storage_leaves_nothing_naming_it" {
  command = plan

  variables {
    image_datastore     = "images"
    vm_datastore        = "fast"
    bootstrap_datastore = "seeds"
    workload_datastores = ["fast", "tank"]
    template_refresh = {
      storage          = "fast"
      import_datastore = "images"
      iso_datastore    = "seeds"
    }
  }

  assert {
    condition = alltrue([
      for acls in [
        proxmox_acl.cluster_api, proxmox_acl.clusters, proxmox_acl.provisioner, proxmox_acl.template_builder,
        proxmox_acl.management_csi, proxmox_acl.management_csi_backups,
      ] : alltrue([for k, a in acls : !can(regex("^/storage/local( |-lvm )", k))])
    ])
    error_message = "with the storages named, no permission is granted on a storage called local or local-lvm"
  }

  assert {
    condition = !can(regex("\"local(-lvm)?\"", jsonencode([
      yamldecode(helm_release.kubehenge.values[0]),
      yamldecode(helm_release.cluster_api_providers.values[0]),
    ])))
    error_message = "with the storages named, no chart value names a storage called local or local-lvm"
  }

  assert {
    condition     = alltrue([for d in proxmox_download_file.talos : d.datastore_id == "images"]) && yamldecode(helm_release.kubehenge.values[0]).proxmox.datastoreAllocate.managementStorages == ["fast", "images", "seeds"]
    error_message = "the disk image goes to the named image storage, and the management storages are the named ones alone"
  }
}

run "vnets_are_granted_in_their_zones" {
  command = plan

  variables {
    bridge           = "vlanz/mgmt"
    workload_bridges = ["vmbr0", "evpn1/web", "vlanz/corp"]
  }

  assert {
    condition = toset([for k in keys(proxmox_acl.cluster_api) : k if strcontains(k, "/sdn/")]) == toset([
      "/sdn/zones/localnetwork/vmbr0 kubehenge-cluster-api-network",
      "/sdn/zones/evpn1/web kubehenge-cluster-api-network",
      "/sdn/zones/vlanz/corp kubehenge-cluster-api-network",
    ])
    error_message = "a VNet is granted in its own zone and a node's bridge in localnetwork, never a VNet under localnetwork"
  }

  assert {
    condition = (
      yamldecode(helm_release.kubehenge.values[0]).clusters.bridges == ["vmbr0", "web", "corp"] &&
      yamldecode(helm_release.kubehenge.values[0]).clusters.bridgePaths == ["/sdn/zones/localnetwork/vmbr0", "/sdn/zones/evpn1/web", "/sdn/zones/vlanz/corp"]
    )
    error_message = "the ClusterClasses take the VNets' names, which a VM's network device uses"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.network_device[0].bridge == "mgmt"])
    error_message = "the management VMs attach to the VNet by its name"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).managementNetwork.bridge == "mgmt"
    error_message = "the controller holds the management side's addresses on the VNet by its name, as clusters name it"
  }
}

run "bridge_with_two_slashes_is_refused" {
  command = plan

  variables {
    workload_bridges = ["evpn1/web/x"]
  }

  expect_failures = [var.workload_bridges]
}

run "template_refresh_off" {
  command = plan

  variables {
    template_refresh = { enabled = false }
  }

  assert {
    condition = (
      length(proxmox_acl.template_builder) == 0 && length(proxmox_user_token.template_builder) == 0 &&
      !contains([for s in helm_release.cluster_api_providers.set_sensitive : s.name], "secrets.kubehenge-template-builder.data.token") &&
      !yamldecode(helm_release.kubehenge.values[0]).templateRefresh.enabled
    )
    error_message = "no template builder unless the refresh is on"
  }
}

run "extra_cluster_namespaces" {
  command = plan

  variables {
    extra_cluster_namespaces = ["team-a", "team-b"]
  }

  assert {
    condition = (
      yamldecode(helm_release.kubehenge.values[0]).interface == { extraNamespaces = ["team-a", "team-b"], offerHARules = false, headlampSignIn = false, headlampActions = false, apiAuditLog = false } &&
      toset(keys(proxmox_acl.provisioner)) == toset([
        "/ kubehenge-audit",
        "/nodes kubehenge-audit",
        "/pool/kubehenge kubehenge-provisioner-pools",
        "/access/groups/kubehenge-clusters kubehenge-provisioner-users",
        "/access/groups/kubehenge-clusters-audit kubehenge-provisioner-users",
        "/access/realm/pve kubehenge-provisioner-realm",
        "/pool/kubehenge-templates kubehenge-templates-audit",
        "/storage/local-lvm kubehenge-cluster-storage",
        "/storage/ceph kubehenge-cluster-storage",
        "/sdn/zones/localnetwork/vmbr0 kubehenge-cluster-api-network",
        "/sdn/zones/localnetwork/vmbr1 kubehenge-cluster-api-network",
      ])
    )
    error_message = "the chart is told the namespaces, and Proxmox VE grants nothing more for them: each cluster's pool still nests under the workload pool"
  }
}

run "node_memory_min" {
  command = plan

  variables {
    node_memory_min_mb = 3072
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.memory[0].dedicated == 4096 && vm.memory[0].floating == 3072])
    error_message = "the balloon may take each node down to node_memory_min_mb"
  }
}

run "node_memory_min_refuses_more_than_the_node" {
  command = plan

  variables {
    node_memory_min_mb = 5120
  }

  expect_failures = [var.node_memory_min_mb]
}

run "node_memory_min_refuses_less_than_talos_needs" {
  command = plan

  variables {
    node_memory_min_mb = 1024
  }

  expect_failures = [var.node_memory_min_mb]
}

run "node_cpu_units" {
  command = apply

  variables {
    node_cpu_units = 4000
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.cpu[0].units == 4000])
    error_message = "node_cpu_units must reach every management VM"
  }
}

run "node_cpu_units_refuses_more_than_cgroup_v2_keeps" {
  command = plan

  variables {
    node_cpu_units = 10001
  }

  expect_failures = [var.node_cpu_units]
}

run "node_cpu_units_refuses_none" {
  command = plan

  variables {
    node_cpu_units = 0
  }

  expect_failures = [var.node_cpu_units]
}

run "extra_cluster_namespaces_refuse_system_ones" {
  command = plan

  variables {
    extra_cluster_namespaces = ["team-a", "capi-system"]
  }

  expect_failures = [var.extra_cluster_namespaces]
}

run "extra_cluster_namespaces_refuse_the_interface_s_own" {
  command = plan

  variables {
    extra_cluster_namespaces = ["clusters"]
  }

  expect_failures = [var.extra_cluster_namespaces]
}

run "providers" {
  command = plan

  assert {
    condition = toset([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : "${p.kind}/${p.name}"
      ]) == toset([
      "CoreProvider/cluster-api",
      "BootstrapProvider/kubeadm", "BootstrapProvider/rke2", "BootstrapProvider/k3s", "BootstrapProvider/talos",
      "ControlPlaneProvider/kubeadm", "ControlPlaneProvider/rke2", "ControlPlaneProvider/k3s", "ControlPlaneProvider/talos",
      "InfrastructureProvider/proxmox", "IPAMProvider/in-cluster", "AddonProvider/helm",
    ])
    error_message = "the provider set differs from Cluster API core, kubeadm, RKE2, k3s, Talos, capmox, in-cluster IPAM and Helm"
  }

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      toset([for op in yamldecode(p.spec.patches[0].patch) : op.value if can(tostring(op.value))]) ==
      toset(["--proxmox-insecure=false", "--proxmox-root-cert-file=/etc/proxmox-ca/ca.crt"])
      if p.name == "proxmox"
    ])
    error_message = "capmox must verify the Proxmox VE certificate"
  }

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      toset([for patch in p.spec.patches : patch.target.name if patch.target.kind == "CustomResourceDefinition"]) ==
      toset(["proxmoxmachines.infrastructure.cluster.x-k8s.io", "proxmoxmachinetemplates.infrastructure.cluster.x-k8s.io"])
      if p.name == "proxmox"
    ])
    error_message = "Kubehenge's capmox build needs the cloudInitStorage field in the machine and machine template CRDs"
  }

  assert {
    condition = toset([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : "${p.kind}/${p.name}"
      if anytrue([for patch in try(p.spec.patches, []) : try(yamldecode(patch.patch).spec.replicas, "set") == null])
      ]) == toset([
      "BootstrapProvider/kubeadm", "BootstrapProvider/rke2", "BootstrapProvider/k3s", "BootstrapProvider/talos",
      "ControlPlaneProvider/kubeadm", "ControlPlaneProvider/rke2", "ControlPlaneProvider/k3s", "ControlPlaneProvider/talos",
    ])
    error_message = "the distributions' providers, and only they, must leave their replica count to Kubehenge's controller"
  }

  assert {
    condition = toset([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : "${p.kind}/${p.name}"
      if anytrue([
        for patch in try(p.spec.patches, []) : try(
          [for op in yamldecode(patch.patch) : op.path if strcontains(op.path, "/livenessProbe/")], []
        ) == ["/spec/template/spec/containers/0/livenessProbe/timeoutSeconds", "/spec/template/spec/containers/0/livenessProbe/failureThreshold"]
      ])
      ]) == toset([
      "CoreProvider/cluster-api",
      "BootstrapProvider/kubeadm", "BootstrapProvider/rke2", "BootstrapProvider/talos",
      "ControlPlaneProvider/kubeadm", "ControlPlaneProvider/rke2", "ControlPlaneProvider/talos",
      "InfrastructureProvider/proxmox", "IPAMProvider/in-cluster", "AddonProvider/helm",
    ])
    error_message = "every provider but the two k3s ones, which have no probes, gets the patient probes"
  }

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => [
        p.spec.manager.leaderElection.leaseDuration, p.spec.manager.leaderElection.renewDeadline,
        p.spec.manager.leaderElection.retryPeriod, p.spec.manager.leaderElection.resourceName,
      ] if can(p.spec.manager.leaderElection)
      } == { for k in [
        "CoreProvider/cluster-api", "BootstrapProvider/kubeadm", "BootstrapProvider/rke2",
        "ControlPlaneProvider/kubeadm", "ControlPlaneProvider/rke2", "InfrastructureProvider/proxmox", "AddonProvider/helm",
    ] : k => ["60s", "40s", "10s", ""] }
    error_message = "every provider that takes lease flags gets the long leases and no lease name; k3s, Talos and in-cluster IPAM take none"
  }

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => p.spec.manager.syncPeriod if can(p.spec.manager.syncPeriod)
    } == { "ControlPlaneProvider/k3s" = "90s" }
    error_message = "the k3s control plane provider, and only it, must check its clusters again within two minutes"
  }

  assert {
    condition = (alltrue([for kind in ["KubeControllerManagerConfig", "KubeSchedulerConfig"] : anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) :
      try(yamldecode(d).kind == kind && yamldecode(d).extraArgs == {
        leader-elect-lease-duration = "60s", leader-elect-renew-deadline = "40s", leader-elect-retry-period = "10s"
      }, false)
      ])]) &&
      yamldecode(helm_release.cluster_api_operator.values[0]).leaderElection.renewDeadline == "40s" &&
      yamldecode(helm_release.cluster_api_operator.values[0]).profilerAddress == ""
    )
    error_message = "kube-controller-manager, kube-scheduler and the operator get the providers' long leases, and the operator no profiler"
  }

  assert {
    condition = anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) :
      try(yamldecode(d).kind == "KubeAPIServerConfig" && yamldecode(d).extraArgs == { event-ttl = "24h" }, false)
    ])
    error_message = "the API server keeps events a day, as long as a failed run is listed"
  }

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "audit-log-path")
    error_message = "without api_audit_log, the API server keeps Talos's audit log file"
  }

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      can(p.spec.deployment.containers[0].resources.requests.memory) && !can(p.spec.deployment.containers[0].resources.limits)
    ])
    error_message = "every provider gets a memory request, and no limit"
  }

  assert {
    condition = alltrue([for v in [
      yamldecode(helm_release.cert_manager.values[0]),
      yamldecode(helm_release.cert_manager.values[0]).cainjector,
      yamldecode(helm_release.cert_manager.values[0]).webhook,
    ] : can(v.resources.requests.memory) && !can(v.resources.limits)])
    error_message = "cert-manager's controller, cainjector and webhook each get a memory request, and no limit"
  }

  assert {
    condition = (
      helm_release.cert_manager.repository == "oci://quay.io/jetstack/charts" &&
      can(regex("^cert-manager@sha256:[0-9a-f]{64}$", helm_release.cert_manager.chart)) &&
      alltrue([for v in [
        yamldecode(helm_release.cert_manager.values[0]),
        yamldecode(helm_release.cert_manager.values[0]).cainjector,
        yamldecode(helm_release.cert_manager.values[0]).webhook,
        yamldecode(helm_release.cert_manager.values[0]).startupapicheck,
        yamldecode(helm_release.cert_manager.values[0]).acmesolver,
      ] : can(regex("^v[^@]+@sha256:[0-9a-f]{64}$", v.image.tag))])
    )
    error_message = "cert-manager's chart is pulled by its digest, and each of its images named by one"
  }

  assert {
    condition     = can(regex("^v[^@]+@sha256:[0-9a-f]{64}$", yamldecode(helm_release.cluster_api_operator.values[0]).image.manager.tag))
    error_message = "the operator's image is named by its digest"
  }

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => p.spec.configSecret.name if can(p.spec.configSecret)
      } == {
      "CoreProvider/cluster-api"       = "cluster-api-variables"
      "ControlPlaneProvider/kubeadm"   = "cluster-api-variables"
      "InfrastructureProvider/proxmox" = "capmox-variables"
    }
    error_message = "only core, kubeadm's control plane and capmox take variables, each from its own secret"
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.cluster-api-variables.data.CLUSTER_TOPOLOGY == "true" &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.capmox-variables.data.ClusterTopology == "true"
    )
    error_message = "ClusterClass needs the ClusterTopology feature in core, kubeadm and capmox"
  }

  assert {
    condition     = !strcontains(helm_release.cluster_api_providers.values[0], "00000000-0000-0000-0000-000000000000")
    error_message = "the token secret must not appear in the release's plain values"
  }

  assert {
    condition     = !can(yamldecode(helm_release.cluster_api_operator.values[0]).configSecret)
    error_message = "a chart-wide configSecret would override every provider's own"
  }
}

# The integration tier installs the providers chart with these values, against the operator's CRDs.
# Their versions and digests are placeholders there, so a dependency update changes only the module.
run "providers_values_match_the_integration_tier" {
  command = apply

  variables {
    controller_image = "registry.example/kubehenge@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  }

  assert {
    condition = { for k, v in yamldecode(replace(replace(helm_release.cluster_api_providers.values[0],
      "/v[0-9]+\\.[0-9]+\\.[0-9]+/", "v0.0.0"),
      "/[0-9a-f]{64}/", "0000000000000000000000000000000000000000000000000000000000000000")) : k => v if k != "chartDigest"
    } == yamldecode(file("../pkg/provisioner/testdata/cluster-api-providers-values.yaml"))
    error_message = "pkg/provisioner/testdata/cluster-api-providers-values.yaml differs from the module's values for the providers chart; bring it up to date"
  }
}

run "registry_mirrors_and_controller_image" {
  command = apply

  variables {
    registry_mirrors = { "ghcr.io" = ["http://192.0.2.5:5000", "https://mirror.example.org"] }
    controller_image = "ghcr.io/kubehenge/kubehenge@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind, "") == "RegistryMirrorConfig"
      ] == [{
        apiVersion = "v1alpha1"
        kind       = "RegistryMirrorConfig"
        name       = "ghcr.io"
        endpoints  = [{ url = "http://192.0.2.5:5000" }, { url = "https://mirror.example.org" }]
    }]
    error_message = "registry mirrors must become Talos RegistryMirrorConfig documents, endpoints in order"
  }

  assert {
    condition = (yamldecode(helm_release.kubehenge.values[0]).image == "ghcr.io/kubehenge/kubehenge@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" &&
    yamldecode(helm_release.cluster_api_providers.values[0]).image == "ghcr.io/kubehenge/kubehenge@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
    error_message = "the controller image must reach both charts, the providers' for its hooks"
  }
}

run "cluster_oidc" {
  command = apply

  variables {
    cluster_oidc = [
      { issuer_url = "https://idp.example/realms/k8s", client_id = "kubernetes", certificate_authority = "-----BEGIN CERTIFICATE-----\n" },
      { issuer_url = "https://login.example", client_id = "lab", username_claim = "sub", username_prefix = "" },
    ]
  }

  assert {
    condition = yamldecode(helm_release.kubehenge.values[0]).clusterOIDC == [
      {
        issuerURL   = "https://idp.example/realms/k8s", clientID = "kubernetes", usernameClaim = "email", usernamePrefix = "oidc:",
        groupsClaim = "groups", groupsPrefix = "oidc:", scopes = ["email", "profile"], certificateAuthority = "-----BEGIN CERTIFICATE-----\n"
      },
      {
        issuerURL   = "https://login.example", clientID = "lab", usernameClaim = "sub", usernamePrefix = "",
        groupsClaim = "groups", groupsPrefix = "oidc:", scopes = ["email", "profile"]
      },
    ]
    error_message = "the providers must reach the chart's clusterOIDC in its own names, defaults filled in"
  }
}

run "headlamp_sign_in" {
  command = plan

  variables {
    headlamp_sign_in = true
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).interface == { extraNamespaces = [], offerHARules = false, headlampSignIn = true, headlampActions = false, apiAuditLog = false }
    error_message = "the chart must be told to have the shared Headlamp sign people in, its namespaces left as they are"
  }
}

run "headlamp_actions" {
  command = plan

  variables {
    headlamp_actions = true
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).interface == { extraNamespaces = [], offerHARules = false, headlampSignIn = false, headlampActions = true, apiAuditLog = false }
    error_message = "the chart must be told to have the shared Headlamp offer its actions, nothing else of the interface changed"
  }
}

run "api_audit_log" {
  command = plan

  variables {
    api_audit_log = true
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).interface == { extraNamespaces = [], offerHARules = false, headlampSignIn = false, headlampActions = false, apiAuditLog = true }
    error_message = "the chart must be told the API server's audit log is there to read, nothing else of the interface changed"
  }

  assert {
    condition = anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) :
      try(yamldecode(d).kind == "KubeAPIServerConfig" && yamldecode(d).extraArgs == { event-ttl = "24h", audit-log-path = "-" }, false)
    ])
    error_message = "the API server writes its audit log to its output, and still keeps events a day"
  }

}

run "mtu" {
  command = plan

  variables {
    mtu = 1450
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.network_device[0].mtu == 1450])
    error_message = "the management VMs' interface must carry the MTU"
  }

  assert {
    condition = anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) :
      try(yamldecode(d).kind == "LinkConfig" && yamldecode(d).name == "lan" && yamldecode(d).mtu == 1450, false)
    ])
    error_message = "the node's own link, by its alias, must carry the MTU"
  }
}

run "mtu_unset" {
  command = plan

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : vm.network_device[0].mtu == null])
    error_message = "without an MTU the interface must keep the bridge's"
  }

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "LinkConfig")
    error_message = "without an MTU the node's link must not be configured"
  }
}

run "mtu_below_ipv6_minimum_is_refused" {
  command = plan

  variables {
    mtu = 1279
  }

  expect_failures = [var.mtu]
}

run "mtu_above_maximum_is_refused" {
  command = plan

  variables {
    mtu = 65521
  }

  expect_failures = [var.mtu]
}

run "audit_policy_is_the_workload_clusters" {
  command = plan

  assert {
    condition = anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) :
      try(yamldecode(d).kind == "KubeAuditPolicyConfig" && yamldecode(d).configuration == yamldecode(file("${path.module}/../charts/kubehenge/files/audit-policy.yaml")), false)
    ])
    error_message = "the API server audits with the workload clusters' policy, from its one file"
  }

  assert {
    condition = anytrue([
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[0]) :
      try(yamldecode(d).kind == "KubeAuditPolicyConfig" && yamldecode(d)["$patch"] == "delete", false)
    ])
    error_message = "Talos's own audit policy is removed before the policy is added"
  }
}

run "cluster_oidc_needs_https" {
  command = plan

  variables {
    cluster_oidc = [{ issuer_url = "http://idp.example", client_id = "kubernetes" }]
  }

  expect_failures = [var.cluster_oidc]
}

run "backup_targets" {
  command = apply

  variables {
    backup_targets = [
      { name = "s3", endpoint = "https://s3.example:8333", bucket = "kubehenge", prefix = "site-a", ca_certificate = "-----BEGIN CERTIFICATE-----\n", checksums = false },
      { name = "aws", bucket = "backups", region = "eu-central-2" },
    ]
  }

  assert {
    condition = yamldecode(helm_release.kubehenge.values[0]).backupTargets == [
      { name = "s3", endpoint = "https://s3.example:8333", bucket = "kubehenge", prefix = "site-a", caCertificate = "-----BEGIN CERTIFICATE-----\n", checksums = false },
      { name = "aws", bucket = "backups", region = "eu-central-2", checksums = true },
    ]
    error_message = "the targets must reach the chart's backupTargets in its own names, checksums on unless switched off"
  }
}

run "backup_targets_need_https_and_names_of_their_own" {
  command = plan

  variables {
    backup_targets = [
      { name = "s3", endpoint = "http://s3.example:8333", bucket = "kubehenge" },
      { name = "s3", bucket = "other" },
    ]
  }

  expect_failures = [var.backup_targets]
}

run "controller_image_needs_a_digest" {
  command = plan

  variables {
    controller_image = "ghcr.io/kubehenge/kubehenge:v0.1.0"
  }

  expect_failures = [var.controller_image]
}

run "a_checkout_needs_a_controller_image" {
  command = plan

  variables {
    controller_image = null
  }

  expect_failures = [helm_release.cluster_api_providers]
}

run "provider_image" {
  command = apply

  variables {
    provider_images = {
      "InfrastructureProvider/proxmox" = "registry.example/capmox@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      "CoreProvider/cluster-api"       = "registry.example/capi@sha256:456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123"
    }
  }

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => p.spec.deployment.containers
      if contains(["InfrastructureProvider/proxmox", "CoreProvider/cluster-api", "AddonProvider/helm"], "${p.kind}/${p.name}")
      } == {
      "InfrastructureProvider/proxmox" = [{
        name      = "manager"
        imageUrl  = "registry.example/capmox@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
        resources = { requests = { cpu = "10m", memory = "64Mi" } }
      }]
      "CoreProvider/cluster-api" = [{
        name      = "manager"
        imageUrl  = "registry.example/capi@sha256:456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123"
        resources = { requests = { cpu = "10m", memory = "128Mi" } }
      }]
      "AddonProvider/helm" = [{
        name      = "manager"
        imageUrl  = local.helm_addon_build.image
        resources = { requests = { cpu = "10m", memory = "64Mi" } }
      }]
    }
    error_message = "the named providers run the given images, in their manager containers, keeping their requests, and the others their tested ones or Kubehenge's builds"
  }
}

run "provider_builds" {
  command = apply

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => p.spec.deployment.containers[0].imageUrl
      } == merge(local.tested_provider_images, {
        "InfrastructureProvider/proxmox" = local.capmox_build.image
        "AddonProvider/helm"             = local.helm_addon_build.image
    })
    error_message = "capmox and the Add-on Provider for Helm at their tested releases run Kubehenge's builds of them, and every other provider its tested image by digest"
  }
}

run "providers_install_from_checked_manifests" {
  command = apply

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      p.spec.fetchConfig == { selector = { matchLabels = {
        "kubehenge.dev/provider-manifests"  = lower("${p.kind}-${p.name}")
        "provider.cluster.x-k8s.io/version" = p.spec.version
      } } }
    ])
    error_message = "every provider must come from the ConfigMap the chart's hook stores its checked files in"
  }

  assert {
    condition = [
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : p.manifests if p.kind == "CoreProvider"
      ] == [{
        metadata   = "https://github.com/kubernetes-sigs/cluster-api/releases/download/${local.tested_versions.cluster_api}/metadata.yaml@sha256:${local.tested_manifests["kubernetes-sigs/cluster-api/releases/download/${local.tested_versions.cluster_api}/metadata.yaml"]}"
        components = "https://github.com/kubernetes-sigs/cluster-api/releases/download/${local.tested_versions.cluster_api}/core-components.yaml@sha256:${local.tested_manifests["kubernetes-sigs/cluster-api/releases/download/${local.tested_versions.cluster_api}/core-components.yaml"]}"
    }]
    error_message = "a provider's files must be its release's, at its version, each with its digest"
  }
}

run "provider_builds_only_on_their_releases" {
  command = apply

  variables {
    version_overrides = { capmox = "v0.9.0", helm_addon = "v0.6.3" }
    provider_images = {
      "InfrastructureProvider/proxmox" = "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      "AddonProvider/helm"             = "registry.k8s.io/cluster-api-helm/cluster-api-helm-controller:v0.6.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    }
    provider_manifests = {
      "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.0/metadata.yaml"                  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.0/infrastructure-components.yaml" = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.3/metadata.yaml"           = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      "kubernetes-sigs/cluster-api-addon-provider-helm/releases/download/v0.6.3/addon-components.yaml"   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    }
  }

  assert {
    condition = {
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      "${p.kind}/${p.name}" => p.spec.deployment.containers[0].imageUrl
      if contains(["InfrastructureProvider/proxmox", "AddonProvider/helm"], "${p.kind}/${p.name}")
    } == var.provider_images
    error_message = "other releases of capmox and the Add-on Provider for Helm run the images given for them"
  }
}

run "a_provider_held_back_needs_its_image_and_digests" {
  command = plan

  variables {
    version_overrides = { capmox = "v0.9.0" }
  }

  expect_failures = [helm_release.cluster_api_providers]
}

run "provider_image_unknown" {
  command = plan

  variables {
    provider_images = { "InfrastructureProvider/vsphere" = "registry.example/capv@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" }
  }

  expect_failures = [var.provider_images]
}

run "provider_image_needs_a_digest" {
  command = plan

  variables {
    provider_images = { "InfrastructureProvider/proxmox" = "registry.example/capmox:v0.9.0" }
  }

  expect_failures = [var.provider_images]
}

run "provider_manifests_need_a_digest" {
  command = plan

  variables {
    provider_manifests = { "ionos-cloud/cluster-api-provider-proxmox/releases/download/v0.9.0/metadata.yaml" = "sha256:0123" }
  }

  expect_failures = [var.provider_manifests]
}

run "single_node_does_not_drain" {
  command = apply

  variables {
    node_addresses = ["192.0.2.11/24"]
  }

  assert {
    condition     = !module.talos_node_0.drain_on_upgrade && length(module.talos_node_1) == 0
    error_message = "a single node has nowhere to drain to"
  }
}

run "rejects_nodes_inside_the_service_range" {
  command = plan

  variables {
    node_addresses = ["10.100.0.11/24"]
    api_address    = "10.100.0.10"
    gateway        = "10.100.0.1"
  }

  expect_failures = [proxmox_virtual_environment_vm.node]
}

run "rejects_overlapping_pod_and_service_ranges" {
  command = plan

  variables {
    pod_subnets     = ["10.96.0.0/16"]
    service_subnets = ["10.96.0.0/12"]
  }

  expect_failures = [proxmox_virtual_environment_vm.node]
}

run "accepts_nodes_beside_moved_ranges" {
  command = plan

  variables {
    node_addresses  = ["10.100.0.11/24"]
    api_address     = "10.100.0.10"
    gateway         = "10.100.0.1"
    service_subnets = ["10.200.0.0/16"]
  }
}

run "rejects_two_nodes" {
  command = plan

  variables {
    node_addresses = ["192.0.2.11/24", "192.0.2.12/24"]
  }

  expect_failures = [var.node_addresses]
}

run "rejects_a_non_pem_ca" {
  command = plan

  variables {
    proxmox_ca_certificate = "not a certificate"
  }

  expect_failures = [var.proxmox_ca_certificate]
}

run "proxmox_insecure" {
  command = plan

  variables {
    proxmox_insecure = true
  }

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      contains([for op in yamldecode(p.spec.patches[0].patch) : op.value if can(tostring(op.value))], "--proxmox-insecure=true")
      if p.name == "proxmox"
    ])
    error_message = "capmox skips verifying the Proxmox VE certificate when told to"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).proxmox.insecure
    error_message = "the controller, and through it the clusters, skip verifying the Proxmox VE certificate when told to"
  }
}

run "takes_a_node_twice" {
  command = plan

  variables {
    proxmox_nodes = ["pve1", "pve2", "pve1"]
  }

  assert {
    condition     = [for n in local.nodes : n.proxmox_node] == ["pve1", "pve2", "pve1"]
    error_message = "three VMs on two nodes take the list in turn"
  }
}

run "rejects_no_node" {
  command = plan

  variables {
    proxmox_nodes = []
  }

  expect_failures = [var.proxmox_nodes]
}

run "no_proxy_leaves_everything_direct" {
  command = plan

  assert {
    condition     = length(helm_release.proxy_operator) == 0 && !strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "HTTPS_PROXY") && !strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "TrustedRootsConfig")
    error_message = "without a proxy the nodes get no proxy environment or trusted root, and there is no proxy release"
  }

  assert {
    condition     = !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "proxy") && !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0])), "proxy") && !can(yamldecode(helm_release.cluster_api_operator.values[0]).env)
    error_message = "without a proxy the controller chart, the providers chart and the operator are told nothing about one"
  }

  assert {
    condition     = alltrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : !can(p.spec.deployment.containers[0].env)])
    error_message = "without a proxy no provider container gets an environment"
  }
}

run "proxy_without_credentials_reaches_workload_nodes" {
  command = plan

  variables {
    proxy = {
      url       = "http://proxy.example.com:3128"
      no_proxy  = "pve.example.org, 192.0.2.0/24,,10.244.0.0/16"
      ca_bundle = "subject=proxy\r\n-----BEGIN CERTIFICATE-----\r\nMIIB\r\n-----END CERTIFICATE-----\r\n"
    }
  }

  assert {
    condition = yamldecode(helm_release.kubehenge.values[0]).proxy.clusterDefault == {
      url      = "http://proxy.example.com:3128"
      noProxy  = ["pve.example.org", "192.0.2.0/24", "10.244.0.0/16"]
      caBundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
    }
    error_message = "the classes get the proxy for workload nodes without one of their own, its exceptions and its authority as certificates alone"
  }
}

run "proxy_reaches_every_downloader" {
  command = plan

  variables {
    proxy = {
      url       = "http://user:hunter2@proxy.example.com:3128"
      no_proxy  = "pve.example.org,192.0.2.0/24,10.244.0.0/16"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
    }
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).proxy.clusterDefault.url == "http://proxy.example.com:3128"
    error_message = "workload clusters get the address without its credentials"
  }

  assert {
    condition = (
      strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "\"HTTPS_PROXY\": \"http://user:hunter2@proxy.example.com:3128\"") &&
      strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "\"NO_PROXY\": \"pve.example.org,192.0.2.0/24,10.244.0.0/16\"") &&
      strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "\"kind\": \"TrustedRootsConfig\"")
    )
    error_message = "the Talos nodes get the proxy in their environment and its authority as a trusted root"
  }

  assert {
    condition     = (yamldecode(helm_release.kubehenge.values[0]).proxy.secret == "kubehenge-proxy" && yamldecode(helm_release.kubehenge.values[0]).proxy.ca == true && length(yamldecode(helm_release.kubehenge.values[0]).proxy.hash) == 64)
    error_message = "the controller chart is told which Secret holds the proxy, and that it has an authority"
  }

  assert {
    condition = (
      [for e in yamldecode(helm_release.cluster_api_operator.values[0]).env.manager : e.name] == ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE"] &&
      yamldecode(helm_release.cluster_api_operator.values[0]).env.manager[0].valueFrom.secretKeyRef.name == "kubehenge-proxy" &&
      length(yamldecode(helm_release.cluster_api_operator.values[0]).volumes) == 2 &&
      length(yamldecode(helm_release.cluster_api_operator.values[0]).volumeMounts.manager) == 2
    )
    error_message = "the operator, which fetches every provider's files, takes the proxy from the Secret and mounts the authority beside its webhook certificate"
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_providers.values[0]).proxy == { secret = "kubehenge-proxy", ca = true } &&
      alltrue([for n in ["kubehenge-proxy", "kubehenge-proxy-addon"] : contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), n)]) &&
      anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : p.name == "helm" && p.spec.deployment.containers[0].env[1].valueFrom.secretKeyRef.name == "kubehenge-proxy-addon"])
    )
    error_message = "the providers' hook downloads, the controller's namespace and the Add-on Provider for Helm each get the proxy"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      p.spec.deployment.containers[0].env[3].name == "SSL_CERT_FILE" &&
      p.spec.deployment.containers[0].env[3].value == "/etc/kubehenge/proxy/ca.crt" &&
      length(p.spec.patches) == 3 &&
      strcontains(p.spec.patches[2].patch, "\"secretName\": \"kubehenge-proxy-addon\"") &&
      strcontains(p.spec.patches[2].patch, "\"mountPath\": \"/etc/kubehenge/proxy\"") &&
      strcontains(p.spec.patches[2].patch, "\"name\": \"proxy-ca\"")
    )])
    error_message = "the Add-on Provider for Helm mounts the authority from its Secret and points SSL_CERT_FILE at it"
  }

  assert {
    condition = alltrue(flatten([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : [
      for q in try(p.spec.patches, []) : can(yamldecode(q.patch)[0]) || !can(yamldecode(q.patch).spec.template.spec)
    ]]))
    error_message = "no provider's map patch holds the pod's spec, whose lists a JSON merge patch would replace with the image and volumes gone"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      [for op in yamldecode(p.spec.patches[2].patch) : [op.op, op.path]] == [
        ["add", "/spec/template/spec/volumes/-"],
        ["add", "/spec/template/spec/containers/0/volumeMounts/-"],
      ]
    )])
    error_message = "the Add-on Provider for Helm's volume and mount are added to the manifest's lists, not put in their place"
  }

  assert {
    condition = alltrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
    p.name == "helm" || !anytrue([for patch in try(p.spec.patches, []) : strcontains(patch.patch, "proxy-ca")])])
    error_message = "only the Add-on Provider for Helm downloads on its own, so no other provider mounts the authority"
  }

  assert {
    condition = alltrue([
      for v in [helm_release.cluster_api_providers.values[0], helm_release.cluster_api_operator.values[0], helm_release.kubehenge.values[0], helm_release.proxy_operator[0].values[0]] :
      !strcontains(v, "hunter2")
    ])
    error_message = "the password reaches no Helm values, which the release records and a plan prints"
  }
}

run "proxy_without_authority" {
  command = plan

  variables {
    proxy = {
      url = "https://proxy.example.com"
    }
  }

  assert {
    condition     = !strcontains(join("", data.talos_machine_configuration.node[0].config_patches), "TrustedRootsConfig") && yamldecode(helm_release.kubehenge.values[0]).proxy.ca == false && length(yamldecode(helm_release.cluster_api_operator.values[0]).volumes) == 1
    error_message = "without an authority nothing is trusted or mounted"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" && length(p.spec.patches) == 2 && length(p.spec.deployment.containers[0].env) == 3
    )])
    error_message = "without an authority the Add-on Provider for Helm gets no volume and no SSL_CERT_FILE"
  }
}

run "rejects_a_proxy_that_is_no_address" {
  command = plan

  variables {
    proxy = {
      url = "proxy.example.com:3128"
    }
  }

  expect_failures = [var.proxy]
}

run "rejects_proxy_exceptions_without_a_proxy" {
  command = plan

  variables {
    proxy = {
      no_proxy = "pve.example.org"
    }
  }

  expect_failures = [var.proxy]
}

run "time_servers_become_time_sync_config" {
  command = apply

  variables {
    time_servers = ["ntp1.example.org", "192.0.2.5"]
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind, "") == "TimeSyncConfig"
      ] == [{
        apiVersion = "v1alpha1"
        kind       = "TimeSyncConfig"
        ntp        = { servers = ["ntp1.example.org", "192.0.2.5"] }
    }]
    error_message = "time servers must become one TimeSyncConfig document, servers in order"
  }
}

run "no_time_servers_keep_talos_defaults" {
  command = apply

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "TimeSyncConfig")
    error_message = "without time servers the nodes keep Talos's default ones"
  }
}

run "time_servers_refuse_urls" {
  command = plan

  variables {
    time_servers = ["http://ntp.example.org"]
  }

  expect_failures = [var.time_servers]
}

run "search_domains_become_resolver_config" {
  command = apply

  variables {
    search_domains = ["corp.example", "example.org"]
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind, "") == "ResolverConfig"
      ] == [{
        apiVersion    = "v1alpha1"
        kind          = "ResolverConfig"
        nameservers   = [{ address = "192.0.2.1" }]
        searchDomains = { domains = ["corp.example", "example.org"] }
    }]
    error_message = "search domains and DNS servers must become one ResolverConfig document, domains in order"
  }
}

run "no_search_domains_keep_talos_defaults" {
  command = apply

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "searchDomains")
    error_message = "without search domains the nodes derive theirs from the host name"
  }
}

run "dns_servers_become_resolver_nameservers_in_order" {
  command = apply

  variables {
    dns_servers = ["192.0.2.53", "192.0.2.1"]
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).nameservers
      if try(yamldecode(d).kind, "") == "ResolverConfig"
    ] == [[{ address = "192.0.2.53" }, { address = "192.0.2.1" }]]
    error_message = "the DNS servers go into the machine configuration's nameservers in their order, so that an apply reaches running nodes"
  }
}

run "no_dns_servers_keep_the_platforms_nameservers" {
  command = apply

  variables {
    dns_servers = []
  }

  assert {
    condition     = !strcontains(data.talos_machine_configuration.node[0].config_patches[1], "ResolverConfig")
    error_message = "without DNS servers or search domains the nodes keep the platform's resolver"
  }
}

run "search_domains_refuse_bad_names" {
  command = plan

  variables {
    search_domains = ["corp example"]
  }

  expect_failures = [var.search_domains]
}

run "search_domains_refuse_seven" {
  command = plan

  variables {
    search_domains = ["a.example", "b.example", "c.example", "d.example", "e.example", "f.example", "g.example"]
  }

  expect_failures = [var.search_domains]
}

run "every_helm_release_that_waits_has_a_long_timeout" {
  command = apply

  assert {
    condition = alltrue([
      for r in [helm_release.cert_manager, helm_release.cluster_api_operator, helm_release.cluster_api_providers, helm_release.kubehenge] :
      r.wait && r.timeout == 900
    ])
    error_message = "a release that waits needs Helm's timeout raised from 300 to 900 seconds for slow image pulls"
  }
}

run "every_helm_release_installs_over_a_failed_one" {
  command = plan

  variables {
    proxy = {
      url       = "http://proxy.example.com:3128"
      no_proxy  = ""
      ca_bundle = ""
    }
  }

  assert {
    condition = alltrue([
      for r in [helm_release.cert_manager, helm_release.cluster_api_operator, helm_release.cluster_api_providers, helm_release.kubehenge, helm_release.proxy_operator[0], helm_release.storage, helm_release.proxmox_csi] :
      r.replace
    ])
    error_message = "a release whose install failed on one etcd timeout is installed again by the next apply, not refused as a name in use"
  }
}

# The virtual IP sits on the link this alias selects. The guest agent's MAC list starts with the
# loopback, and an alias on it left the API address unreachable.
run "the_link_alias_selects_the_one_virtio_nic" {
  command = apply

  assert {
    condition = alltrue([
      for i in [0, 1, 2] : anytrue([
        for d in split("---\n", data.talos_machine_configuration.node[i].config_patches[1]) :
        try(yamldecode(d).kind == "LinkAliasConfig" && yamldecode(d).selector.match == "link.driver == \"virtio_net\"", false)
      ])
    ])
    error_message = "each node's link alias must select its NIC by the virtio driver"
  }

  assert {
    condition     = alltrue([for vm in proxmox_virtual_environment_vm.node : length(vm.network_device) == 1 && vm.network_device[0].model == "virtio"])
    error_message = "the alias matches exactly one link only while each node has one virtio NIC"
  }
}

# IPv6 and dual-stack. The IPv4 runs above hold the unchanged default.
run "dual_stack_ipv4_first" {
  command = apply

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
    dns_servers         = ["192.0.2.1", "2001:db8:1::53"]
  }

  assert {
    condition = alltrue([
      for i, c in [for vm in proxmox_virtual_environment_vm.node : vm.initialization[0].ip_config[0]] : # spellchecker:disable-line
      length(c.ipv4) == 1 && length(c.ipv6) == 1 &&
      c.ipv4[0].address == "192.0.2.${11 + i}/24" &&
      c.ipv4[0].gateway == "192.0.2.1" &&
      c.ipv6[0].address == "2001:db8:1::${11 + i}/64" &&
      c.ipv6[0].gateway == "2001:db8:1::1"
    ])
    error_message = "each VM takes node i's address and the gateway of both families"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind == "KubeNetworkConfig", false)
      ] == [{
        apiVersion     = "v1alpha1"
        kind           = "KubeNetworkConfig"
        podSubnets     = ["10.244.0.0/16", "fd5e:4b1c:9a20::/56"]
        serviceSubnets = ["10.96.0.0/12", "fd5e:4b1c:9a21::/112"]
    }]
    error_message = "the pod and service ranges are one per family, in ip_families order"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).nodeIP
      if can(yamldecode(d).nodeIP)
      ] == [{ validSubnets = ["192.0.2.0/24", "2001:db8:1::/64"] }] && [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if can(yamldecode(d).cluster.etcd)
    ] == [{ cluster = { etcd = { advertisedSubnets = ["192.0.2.0/24"], extraArgs = { auto-compaction-mode = "periodic", auto-compaction-retention = "1h", election-timeout = "5000", heartbeat-interval = "500", quota-backend-bytes = "8589934592" } } } }]
    error_message = "the kubelet picks its addresses from both node networks, primary first, and etcd advertises the primary one"
  }

  assert {
    condition     = output.api_endpoint == "https://192.0.2.10:6443"
    error_message = "an IPv4-first cluster's endpoint is the IPv4 virtual IP"
  }

  assert {
    condition = yamldecode(helm_release.kubehenge.values[0]).managementNetwork.nodes == {
      "192.0.2.11"     = "kubehenge-cp-0", "192.0.2.12" = "kubehenge-cp-1", "192.0.2.13" = "kubehenge-cp-2",
      "2001:db8:1::11" = "kubehenge-cp-0", "2001:db8:1::12" = "kubehenge-cp-1", "2001:db8:1::13" = "kubehenge-cp-2",
    }
    error_message = "the controller names each management node by its address of either family"
  }
}

run "dual_stack_ipv6_first" {
  command = apply

  variables {
    ip_families         = ["IPv6", "IPv4"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
    api_address         = "2001:db8:1::10"
    dns_servers         = ["2001:db8:1::53", "192.0.2.1"]
  }

  assert {
    condition = alltrue([
      for i, c in [for vm in proxmox_virtual_environment_vm.node : vm.initialization[0].ip_config[0]] : # spellchecker:disable-line
      length(c.ipv4) == 1 && length(c.ipv6) == 1 &&
      c.ipv4[0].address == "192.0.2.${11 + i}/24" &&
      c.ipv6[0].address == "2001:db8:1::${11 + i}/64"
    ])
    error_message = "each VM takes node i's address of both families"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind == "KubeNetworkConfig", false)
      ] == [{
        apiVersion     = "v1alpha1"
        kind           = "KubeNetworkConfig"
        podSubnets     = ["fd5e:4b1c:9a20::/56", "10.244.0.0/16"]
        serviceSubnets = ["fd5e:4b1c:9a21::/112", "10.96.0.0/12"]
    }]
    error_message = "the ranges follow ip_families order, IPv6 first"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).nodeIP
      if can(yamldecode(d).nodeIP)
      ] == [{ validSubnets = ["2001:db8:1::/64", "192.0.2.0/24"] }] && [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if can(yamldecode(d).cluster.etcd)
    ] == [{ cluster = { etcd = { advertisedSubnets = ["2001:db8:1::/64"], extraArgs = { auto-compaction-mode = "periodic", auto-compaction-retention = "1h", election-timeout = "5000", heartbeat-interval = "500", quota-backend-bytes = "8589934592" } } } }]
    error_message = "the kubelet picks the IPv6 address first, and etcd advertises the IPv6 network"
  }

  assert {
    condition     = output.api_endpoint == "https://[2001:db8:1::10]:6443"
    error_message = "an IPv6 virtual IP is bracketed in the API endpoint"
  }
}

run "ipv6_only" {
  command = apply

  variables {
    ip_families         = ["IPv6"]
    node_addresses      = []
    gateway             = null
    node_addresses_ipv6 = ["2001:db8:1::11/64"]
    gateway_ipv6        = "2001:db8:1::1"
    api_address         = "2001:db8:1::10"
    dns_servers         = ["2001:db8:1::53"]
  }

  assert {
    condition = alltrue([
      for c in [for vm in proxmox_virtual_environment_vm.node : vm.initialization[0].ip_config[0]] : # spellchecker:disable-line
      length(c.ipv4) == 0 && length(c.ipv6) == 1 &&
      c.ipv6[0].address == "2001:db8:1::11/64" &&
      c.ipv6[0].gateway == "2001:db8:1::1"
    ])
    error_message = "an IPv6-only VM gets an ipv6 block and no ipv4 block"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if try(yamldecode(d).kind == "KubeNetworkConfig", false)
      ] == [{
        apiVersion     = "v1alpha1"
        kind           = "KubeNetworkConfig"
        podSubnets     = ["fd5e:4b1c:9a20::/56"]
        serviceSubnets = ["fd5e:4b1c:9a21::/112"]
    }]
    error_message = "an IPv6-only cluster takes the IPv6 default ranges"
  }

  assert {
    condition = [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d).nodeIP
      if can(yamldecode(d).nodeIP)
      ] == [{ validSubnets = ["2001:db8:1::/64"] }] && [
      for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : yamldecode(d)
      if can(yamldecode(d).cluster.etcd)
    ] == [{ cluster = { etcd = { advertisedSubnets = ["2001:db8:1::/64"], extraArgs = { auto-compaction-mode = "periodic", auto-compaction-retention = "1h", election-timeout = "5000", heartbeat-interval = "500", quota-backend-bytes = "8589934592" } } } }]
    error_message = "the kubelet and etcd use the IPv6 node network"
  }

  assert {
    condition     = output.api_endpoint == "https://[2001:db8:1::10]:6443"
    error_message = "an IPv6 virtual IP is bracketed in the API endpoint"
  }
}

run "ipv4_config_has_no_ipv6_patch" {
  command = apply

  assert {
    condition     = !anytrue([for d in split("---\n", data.talos_machine_configuration.node[0].config_patches[1]) : can(yamldecode(d).nodeIP) || can(yamldecode(d).cluster.etcd.advertisedSubnets)])
    error_message = "an IPv4-only cluster's Talos config carries no kubelet or etcd address settings"
  }

  assert {
    condition = alltrue([
      for c in [for vm in proxmox_virtual_environment_vm.node : vm.initialization[0].ip_config[0]] : # spellchecker:disable-line
      length(c.ipv4) == 1 && length(c.ipv6) == 0
    ])
    error_message = "an IPv4-only VM gets no ipv6 block"
  }
}

run "rejects_an_ipv6_address_in_node_addresses" {
  command = plan

  variables {
    node_addresses = ["2001:db8:1::11/64"]
  }

  expect_failures = [var.node_addresses]
}

run "rejects_subnets_in_the_wrong_family_order" {
  command = plan

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
    dns_servers         = ["192.0.2.1", "2001:db8:1::53"]
    pod_subnets         = ["fd5e:4b1c:9a20::/56", "10.244.0.0/16"]
  }

  expect_failures = [var.pod_subnets]
}

run "rejects_dual_stack_without_an_ipv6_gateway" {
  command = plan

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    dns_servers         = ["192.0.2.1", "2001:db8:1::53"]
  }

  expect_failures = [var.gateway_ipv6]
}

run "rejects_dual_stack_without_an_ipv6_dns_server" {
  command = plan

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
  }

  expect_failures = [var.dns_servers]
}

run "rejects_an_ipv6_pod_range_longer_than_63" {
  command = plan

  variables {
    ip_families         = ["IPv6"]
    node_addresses      = []
    gateway             = null
    node_addresses_ipv6 = ["2001:db8:1::11/64"]
    gateway_ipv6        = "2001:db8:1::1"
    api_address         = "2001:db8:1::10"
    dns_servers         = ["2001:db8:1::53"]
    pod_subnets         = ["fd5e:4b1c:9a20::/64"]
  }

  expect_failures = [var.pod_subnets]
}

run "rejects_an_ipv6_pod_range_over_the_node_network" {
  command = plan

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
    dns_servers         = ["192.0.2.1", "2001:db8:1::53"]
    pod_subnets         = ["10.244.0.0/16", "2001:db8:1::/56"]
  }

  expect_failures = [proxmox_virtual_environment_vm.node]
}

run "accepts_an_ipv6_range_beside_the_node_network" {
  command = plan

  variables {
    ip_families         = ["IPv4", "IPv6"]
    node_addresses_ipv6 = ["2001:db8:1::11/64", "2001:db8:1::12/64", "2001:db8:1::13/64"]
    gateway_ipv6        = "2001:db8:1::1"
    dns_servers         = ["192.0.2.1", "2001:db8:1::53"]
    pod_subnets         = ["10.244.0.0/16", "2001:db8:2::/56"]
  }
}

run "site_ca_without_proxy_reaches_the_provider_hooks" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition = (
      length(helm_release.proxy_operator) == 1 &&
      yamldecode(helm_release.proxy_operator[0].values[0]).data == { "ca.crt" = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n" } &&
      yamldecode(helm_release.cluster_api_providers.values[0]).proxy == { ca = true, caSecret = "kubehenge-proxy" } &&
      yamldecode(helm_release.kubehenge.values[0]).proxy == { ca = true, caSecret = "kubehenge-proxy" }
    )
    error_message = "with a site CA and no proxy, the Secret the hook Jobs and the controller mount holds the site CA alone, and the charts are told it holds an authority and no proxy"
  }

  assert {
    condition     = yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy"].data == { "ca.crt" = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n" }
    error_message = "the controller's namespace gets the site CA in the same Secret"
  }
}

run "site_ca_without_proxy_reaches_the_operator" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_operator.values[0]).env.manager == [{ name = "SSL_CERT_FILE", value = "/etc/kubehenge/proxy/ca.crt" }] &&
      length(yamldecode(helm_release.cluster_api_operator.values[0]).volumes) == 2 &&
      yamldecode(helm_release.cluster_api_operator.values[0]).volumes[1].secret.secretName == "kubehenge-proxy" &&
      length(yamldecode(helm_release.cluster_api_operator.values[0]).volumeMounts.manager) == 2
    )
    error_message = "with a site CA and no proxy, the operator trusts it from the mounted Secret and gets no proxy variable"
  }
}

run "site_ca_without_proxy_reaches_the_helm_addon_provider" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition     = yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data == { "ca.crt" = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n" }
    error_message = "the Add-on Provider for Helm's Secret holds the site CA, with no proxy exceptions"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      [for e in p.spec.deployment.containers[0].env : e.name] == ["SSL_CERT_FILE"] &&
      length(p.spec.patches) == 3 &&
      strcontains(p.spec.patches[2].patch, "\"secretName\": \"kubehenge-proxy-addon\"")
    )])
    error_message = "the Add-on Provider for Helm trusts the site CA from its Secret and takes no proxy variable"
  }
}

run "site_ca_and_proxy_authority_reach_every_downloader" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
    proxy = {
      url       = "https://proxy.example.com"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition = (
      yamldecode(helm_release.proxy_operator[0].values[0]).data["ca.crt"] == "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n\n-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----" &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy"].data["ca.crt"] == yamldecode(helm_release.proxy_operator[0].values[0]).data["ca.crt"] &&
      strcontains(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"], "SITECA") &&
      strcontains(yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"], "PROXYCA")
    )
    error_message = "with both, the operator's, the controller's and the Add-on Provider for Helm's Secrets hold the site CA and the proxy's authority"
  }

  assert {
    condition = (
      [for e in yamldecode(helm_release.cluster_api_operator.values[0]).env.manager : e.name] == ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE"] &&
      yamldecode(helm_release.cluster_api_providers.values[0]).proxy == { secret = "kubehenge-proxy", ca = true } &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.secret == "kubehenge-proxy" &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.ca == true
    )
    error_message = "with both, the proxy variables stay and the charts mount the authorities from the proxy's Secret"
  }
}

run "proxy_without_authority_nor_site_ca_is_unchanged" {
  command = plan

  variables {
    proxy = {
      url      = "https://proxy.example.com"
      no_proxy = "pve.example.org"
    }
  }

  assert {
    condition = (
      yamldecode(helm_release.proxy_operator[0].values[0]).data == { NO_PROXY = "pve.example.org", no_proxy = "pve.example.org" } &&
      yamldecode(helm_release.cluster_api_providers.values[0]).proxy == { secret = "kubehenge-proxy", ca = false } &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.secret == "kubehenge-proxy" &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.ca == false &&
      [for e in yamldecode(helm_release.cluster_api_operator.values[0]).env.manager : e.name] == ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"] &&
      length(yamldecode(helm_release.cluster_api_operator.values[0]).volumes) == 1
    )
    error_message = "a proxy without an authority and no site CA leaves the Secrets and the charts' values as they were"
  }
}

run "neither_site_ca_nor_proxy_is_unchanged" {
  command = plan

  assert {
    condition = (
      length(helm_release.proxy_operator) == 0 &&
      !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "proxy") &&
      !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0])), "proxy") &&
      !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), "kubehenge-proxy") &&
      !contains(keys(yamldecode(helm_release.cluster_api_providers.values[0]).secrets), "kubehenge-proxy-addon") &&
      !can(yamldecode(helm_release.cluster_api_operator.values[0]).env)
    )
    error_message = "without a site CA and a proxy no Secret, release or chart value is added"
  }
}

run "proxy_authority_alone_is_trusted_as_before" {
  command = plan

  variables {
    proxy = {
      url       = "https://proxy.example.com"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition = (
      yamldecode(helm_release.proxy_operator[0].values[0]).data["ca.crt"] == "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----" &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets["kubehenge-proxy-addon"].data["ca.crt"] == "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----" &&
      yamldecode(helm_release.cluster_api_providers.values[0]).proxy == { secret = "kubehenge-proxy", ca = true } &&
      [for e in yamldecode(helm_release.cluster_api_operator.values[0]).env.manager : e.name] == ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SSL_CERT_FILE"]
    )
    error_message = "a proxy authority without a site CA is mounted and trusted as before"
  }

  # A pod that keeps running keeps the authority it read as it started.
  assert {
    condition = (
      yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations["kubehenge.dev/trusted-ca"] == sha256("-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----") &&
      anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
        p.name == "helm" &&
        yamldecode(p.spec.patches[1].patch).spec.template.metadata.annotations["kubehenge.dev/trusted-ca"] == sha256("-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----")
      )])
    )
    error_message = "the operator's and the Add-on Provider for Helm's pods carry the hash of the proxy's authority, so that a new one restarts them"
  }
}

run "site_ca_rolls_the_operator_and_the_helm_addon_provider" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition     = yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations == { "kubehenge.dev/trusted-ca" = sha256("-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n") }
    error_message = "the operator's pods carry the hash of the authorities they trust, so that a new site CA restarts them"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      yamldecode(p.spec.patches[1].patch).spec.template.metadata.annotations == { "kubehenge.dev/trusted-ca" = sha256("-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n") }
    )])
    error_message = "the Add-on Provider for Helm's pods carry the hash of the authorities they trust, so that a new site CA restarts them"
  }
}

run "another_site_ca_rolls_them_again" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nROTATED\n-----END CERTIFICATE-----\n"
    chart_repositories = {
      mirrors   = { "ghcr.io" = "oci://registry.example.org/ghcr" }
      ca_bundle = "-----BEGIN CERTIFICATE-----\nMIRRORCA\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations["kubehenge.dev/trusted-ca"] == sha256("-----BEGIN CERTIFICATE-----\nROTATED\n-----END CERTIFICATE-----\n") &&
      yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations["kubehenge.dev/trusted-ca"] != sha256("-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n")
    )
    error_message = "a different site CA gives the operator's pods a different hash"
  }

  assert {
    condition = anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
      p.name == "helm" &&
      yamldecode(p.spec.patches[1].patch).spec.template.metadata.annotations["kubehenge.dev/trusted-ca"] == sha256("-----BEGIN CERTIFICATE-----\nROTATED\n-----END CERTIFICATE-----\n\n-----BEGIN CERTIFICATE-----\nMIRRORCA\n-----END CERTIFICATE-----")
    )])
    error_message = "the Add-on Provider for Helm's hash covers every authority in its file, the chart mirror's included"
  }
}

run "a_new_proxy_authority_rolls_the_operator" {
  command = plan

  variables {
    site_ca = "-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n"
    proxy = {
      url       = "https://proxy.example.com"
      ca_bundle = "-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----"
    }
  }

  assert {
    condition     = yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations["kubehenge.dev/trusted-ca"] == sha256("-----BEGIN CERTIFICATE-----\nSITECA\n-----END CERTIFICATE-----\n\n-----BEGIN CERTIFICATE-----\nPROXYCA\n-----END CERTIFICATE-----")
    error_message = "the operator's hash covers the proxy's authority beside the site CA"
  }
}

run "no_proxy_and_no_authority_rolls_nothing" {
  command = plan

  assert {
    condition = (
      !contains(keys(yamldecode(helm_release.cluster_api_operator.values[0])), "podAnnotations") &&
      !contains(keys(yamldecode(helm_release.kubehenge.values[0])), "proxy") &&
      alltrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : p.name != "helm" || length(p.spec.patches) == 1])
    )
    error_message = "without a proxy or an authority no pod gets an annotation"
  }
}

run "proxy_setting_rolls_the_operator_the_helm_addon_provider_and_the_controller" {
  command = plan

  variables {
    proxy = {
      url      = "http://alice:pw@proxy.example.com:3128"
      no_proxy = "pve.example.org"
    }
  }

  assert {
    condition = (
      yamldecode(helm_release.cluster_api_operator.values[0]).podAnnotations == { "kubehenge.dev/proxy" = sha256(jsonencode(["00000000-0000-0000-0000-000000000000", var.proxy])) } &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.hash == sha256(jsonencode(["00000000-0000-0000-0000-000000000000", var.proxy])) &&
      anytrue([for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : (
        p.name == "helm" &&
        yamldecode(p.spec.patches[1].patch).spec.template.metadata.annotations == { "kubehenge.dev/proxy" = sha256(jsonencode(["00000000-0000-0000-0000-000000000000", var.proxy])) }
      )])
    )
    error_message = "the operator, the Add-on Provider for Helm and the controller carry one hash of the whole proxy setting, so that a new address, exception or password restarts them"
  }

  assert {
    condition     = !strcontains(helm_release.kubehenge.values[0], "pw@") && !strcontains(join("", [for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers : try(p.spec.patches[1].patch, "")]), "pw")
    error_message = "the hash never carries the password"
  }
}

run "proxy_password_change_changes_the_hash" {
  command = plan

  variables {
    proxy = { url = "http://alice:other@proxy.example.com:3128", no_proxy = "pve.example.org" }
  }

  assert {
    condition = (
      yamldecode(helm_release.kubehenge.values[0]).proxy.hash == sha256(jsonencode(["00000000-0000-0000-0000-000000000000", var.proxy])) &&
      yamldecode(helm_release.kubehenge.values[0]).proxy.hash != sha256(jsonencode(["00000000-0000-0000-0000-000000000000", { url = "http://alice:pw@proxy.example.com:3128", no_proxy = "pve.example.org", ca_bundle = "" }]))
    )
    error_message = "a rotated password changes the hash, and the hash is keyed"
  }
}

run "one_node_has_no_relay" {
  command = plan

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      !strcontains(p.spec.patches[0].patch, "initContainers") &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.capmox-variables.data.PROXMOX_URL == "https://pve.example.org:8006"
      if p.name == "proxmox"
    ])
    error_message = "without fallback addresses capmox gets the endpoint and no relay"
  }

  assert {
    condition     = length(yamldecode(helm_release.kubehenge.values[0]).proxmox.fallbackUrls) == 0
    error_message = "the chart's fallback list must be empty without fallback addresses"
  }
}

run "fallback_endpoints_put_the_relay_beside_capmox" {
  command = plan

  variables {
    proxmox_fallback_endpoints = ["https://pve2.example.org:8006"]
  }

  assert {
    condition = alltrue([
      for p in yamldecode(helm_release.cluster_api_providers.values[0]).providers :
      anytrue([for op in yamldecode(p.spec.patches[0].patch) : op.path == "/spec/template/spec/initContainers" && op.value[0].restartPolicy == "Always" && op.value[0].args[0] == "pve-proxy" && contains(op.value[0].args, "--proxmox-fallback-urls=https://pve2.example.org:8006")]) &&
      yamldecode(helm_release.cluster_api_providers.values[0]).secrets.capmox-variables.data.PROXMOX_URL == "http://127.0.0.1:8006"
      if p.name == "proxmox"
    ])
    error_message = "capmox must name the relay on loopback, which runs as a native sidecar with the fallback addresses"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).proxmox.fallbackUrls == ["https://pve2.example.org:8006"]
    error_message = "the chart must get the fallback addresses"
  }
}

run "fallback_endpoints_change_capmoxs_config_hash" {
  command = plan

  variables {
    proxmox_fallback_endpoints = ["https://pve2.example.org:8006"]
  }

  assert {
    condition     = local.config_hash["capmox-variables"] != nonsensitive(sha256(jsonencode([{ PROXMOX_URL = "https://pve.example.org:8006", PROXMOX_TOKEN = proxmox_user_token.cluster_api.id, ClusterTopology = "true" }, local.cluster_api_token_secret, var.proxmox_ca_certificate, var.proxmox_insecure, []])))
    error_message = "a fallback address must roll capmox"
  }
}

run "rejects_a_fallback_endpoint_that_is_not_https" {
  command = plan

  variables {
    proxmox_fallback_endpoints = ["http://x"]
  }

  expect_failures = [var.proxmox_fallback_endpoints]
}

run "rejects_a_fallback_endpoint_equal_to_the_endpoint" {
  command = plan

  variables {
    proxmox_fallback_endpoints = ["https://pve.example.org:8006"]
  }

  expect_failures = [var.proxmox_fallback_endpoints]
}

run "apply_endpoint_is_the_providers_alone" {
  command = plan

  variables {
    proxmox_apply_endpoint = "https://pve2.example.org:8006"
  }

  assert {
    condition     = yamldecode(helm_release.kubehenge.values[0]).proxmox.url == "https://pve.example.org:8006"
    error_message = "the apply endpoint must reach the provider only, not the components"
  }
}

run "controller_and_csi_plugin_roll_on_a_changed_proxmox_trust" {
  command = apply

  assert {
    condition = (
      can(regex("^[0-9a-f]{64}$", yamldecode(helm_release.kubehenge.values[0]).proxmox.trustHash)) &&
      yamldecode(helm_release.proxmox_csi.values[0]).controller.podAnnotations["kubehenge.dev/proxmox-trust"] == local.csi_trust_hash &&
      local.csi_trust_hash != local.controller_trust_hash
    )
    error_message = "the controller and the management CSI plugin must carry a hash of the CA and token they read once, and never the values"
  }
}

run "a_changed_proxmox_ca_changes_the_trust_hashes" {
  command = apply

  variables {
    proxmox_ca_certificate = "-----BEGIN CERTIFICATE-----\nMIIC\n-----END CERTIFICATE-----\n"
  }

  assert {
    condition = (
      local.controller_trust_hash != sha256(jsonencode(["-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", proxmox_user_token.provisioner.value])) &&
      local.csi_trust_hash != sha256(jsonencode(["-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", proxmox_user_token.management_csi.value, var.proxmox_endpoint, var.proxmox_insecure]))
    )
    error_message = "a new CA must give both a new hash"
  }
}
