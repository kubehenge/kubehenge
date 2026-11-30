#!/bin/sh
# Shared steps of the management-cluster end-to-end tests. Sourced after `set -eu`, with $dir set to
# the root configuration under test. TF_VAR_proxmox_api_token must be set; TOFU selects the binary;
# KUBEHENGE_PROXMOX_CA is the API's CA if the system does not trust it.

: "${dir:?set dir to the root configuration before sourcing lib.sh}"
: "${TF_VAR_proxmox_api_token:?TF_VAR_proxmox_api_token must be set}"
tofu=${TOFU:-tofu}
curl_ca=
[ -n "${KUBEHENGE_PROXMOX_CA:-}" ] && curl_ca="--cacert ${KUBEHENGE_PROXMOX_CA}"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export KUBECONFIG="${work}/kubeconfig"
provider_kinds=coreproviders,bootstrapproviders,controlplaneproviders,infrastructureproviders,ipamproviders,addonproviders

# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

# The root module in ${dir} calls this checkout's module, whose lock checks the providers: OpenTofu
# reads only the root module's.
apply_management_cluster() {
    cp "$(dirname "$0")/../../management-cluster/.terraform.lock.hcl" "${dir}/"
    "${tofu}" -chdir="${dir}" init -input=false -lockfile=readonly > /dev/null
    "${tofu}" -chdir="${dir}" apply -input=false -auto-approve
    "${tofu}" -chdir="${dir}" output -raw kubeconfig > "${KUBECONFIG}"
    "${tofu}" -chdir="${dir}" output -json proxmox_objects > "${work}/objects.json"
    # For CI's guard, which samples the management node's memory from inside it once this is here.
    (umask 077 && "${tofu}" -chdir="${dir}" output -raw talosconfig > "${dir}/talosconfig") || rm -f "${dir}/talosconfig"
}

check_nodes() {
    kubectl wait --for=condition=Ready nodes --all --timeout=10m
    kubectl get nodes -o wide
}

# providers_ready: whether every provider runs the version its spec names and is Ready. Not with
# kubectl wait, which cannot compare two fields of the object, the installed version with the spec's.
providers_ready() {
    kubectl get "${provider_kinds}" --all-namespaces -o json | jq -e '.items | length > 0 and all(.[];
        .status.installedVersion == .spec.version and any(.status.conditions[]?; .type == "Ready" and .status == "True"))' > /dev/null
}

check_providers() {
    until_true 900 "every provider ready at its version" providers_ready
    kubectl get "${provider_kinds}" --all-namespaces
    providers=$(kubectl get "${provider_kinds}" --all-namespaces -o name)
    for p in cluster-api kubeadm rke2 k3s talos proxmox in-cluster helm; do
        printf '%s\n' "${providers}" | grep -q "/${p}\$" || fail "provider ${p} is missing"
    done
    kubectl get deployments --all-namespaces -l cluster.x-k8s.io/provider \
        -o jsonpath='{range .items[*]}{.metadata.namespace} {.metadata.name}{"\n"}{end}' |
        while read -r ns name; do
            kubectl -n "${ns}" rollout status "deployment/${name}" --timeout=10m
        done
}

# installed_version <provider name>: the version the operator reports as installed.
installed_version() {
    kubectl get "${provider_kinds}" --all-namespaces -o json |
        jq -r --arg n "$1" '.items[] | select(.metadata.name == $n) | .status.installedVersion' | head -n 1
}

has_clusterclass_crd() { kubectl get crd clusterclasses.cluster.x-k8s.io > /dev/null; }

# provider_runs_with <provider label> <argument>: whether that provider's Deployments run with the
# argument. Sets seen to the arguments found.
provider_runs_with() {
    seen=$(kubectl get deployment --all-namespaces -l "cluster.x-k8s.io/provider=$1" \
        -o jsonpath='{.items[*].spec.template.spec.containers[0].args}') || return 1
    case "${seen}" in
        *"$2"*) ;;
        *) return 1 ;;
    esac
}

# The checks poll: should the operator install a provider again, it replaces the Deployments.
check_topology_and_tls() {
    until_true 300 "the ClusterClass CRD" has_clusterclass_crd
    until_true 300 "capmox verifies the Proxmox VE certificate" provider_runs_with infrastructure-proxmox --proxmox-insecure=false
    for provider in cluster-api control-plane-kubeadm infrastructure-proxmox; do
        until_true 300 "ClusterTopology enabled in ${provider}" provider_runs_with "${provider}" ClusterTopology=true
    done
}

# claim_bound: the backup volume's claim is bound. Sets seen to its phase.
claim_bound() {
    seen=$(kubectl -n kubehenge-system get pvc kubehenge-backups -o jsonpath='{.status.phase}' 2>&1)
    [ "${seen}" = Bound ]
}

# backup_store_ready: the store behind the backup volume has a ready pod.
backup_store_ready() {
    kubectl -n kubehenge-system get deployment kubehenge-backup-store -o json |
        jq -e '(.status.readyReplicas // 0) >= 1' > /dev/null
}

# nodes_labelled_for_zones: every node carries the CSI plugin's region and a zone. The controller
# sets the labels each minute.
nodes_labelled_for_zones() {
    kubectl get nodes -o json | jq -e '.items | length > 0 and all(.[];
        .metadata.labels["topology.kubernetes.io/region"] == "kubehenge" and (.metadata.labels["topology.kubernetes.io/zone"] // "") != "")' > /dev/null
}

# check_backup_volume: the volume the module made for the management cluster's backups is bound,
# its store is up where its disk can stay attached (on a node's own storage it sleeps between
# backups) and the nodes carry the topology labels the volume's placement needs.
check_backup_volume() {
    until_true 300 "the claim kubehenge-system/kubehenge-backups bound" claim_bound
    idle=$(kubectl -n kubehenge-system get deployment kubehenge-backup-store -o jsonpath='{.metadata.annotations.kubehenge\.dev/idle-replicas}')
    case "${idle}" in
        1) until_true 600 "the backup volume's store ready" backup_store_ready ;;
        0) echo "the backup volume's store sleeps between backups, on a node's own storage" ;;
        *) fail "the backup volume's store has no idle replicas, but '${idle}'" ;;
    esac
    until_true 300 "every node labelled with the plugin's region and a zone" nodes_labelled_for_zones
}

check_kubehenge() {
    kubectl -n kubehenge-system rollout status deployment/kubehenge-controller --timeout=10m
    # Cluster API reached the controller's lifecycle hook and knows what it serves.
    kubectl wait --for=condition=Discovered extensionconfig/kubehenge --timeout=5m
    for hook in BeforeClusterCreate BeforeClusterUpgrade BeforeClusterDelete; do
        kubectl get extensionconfig kubehenge -o json |
            jq -e --arg h "${hook}" '[.status.handlers[] | select(.requestHook.hook == $h)] | length == 1' > /dev/null ||
            fail "the controller does not serve ${hook}"
    done
    for class in kubehenge-rke2 kubehenge-k3s kubehenge-kubeadm kubehenge-talos; do
        kubectl -n kubehenge-system wait --for=condition=VariablesReady "clusterclass/${class}" --timeout=5m
        # No cluster uses a class yet, so its distribution's controllers do not run, and its
        # control-plane and bootstrap templates wait in their ConfigMap.
        until_true 300 "${class}'s providers idle" providers_idle "${class}"
        templates=$(kubectl -n kubehenge-system get configmap "${class}" -o jsonpath='{.data.templates\.yaml}')
        # grep -c exits non-zero when it counts none, which the comparison reports.
        kinds=$(printf '%s\n' "${templates}" | grep -c '^kind:' || true)
        [ "${kinds}" = 2 ] || fail "${class}'s ConfigMap does not hold its control-plane and bootstrap templates"
    done
}

# netpol_probe <namespace> <name> [labels]: an agnhost pod that only waits, at Pod Security's
# restricted level. The overrides merge into the container by its name, which kubectl run gives
# the pod's.
netpol_probe() {
    netpol_overrides=$(printf '{"apiVersion":"v1","spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"%s","resources":{"requests":{"cpu":"10m","memory":"16Mi"},"limits":{"memory":"128Mi"}},"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' "$2")
    kubectl -n "$1" run "$2" --image="${agnhost}" --restart=Never --labels="${3:-app=$2}" \
        --override-type=strategic --overrides="${netpol_overrides}" -- pause
    kubectl -n "$1" wait --for=condition=Ready "pod/$2" --timeout=5m
}
# netpol_connect <namespace/pod> <host:port>: agnhost's verdict, empty when it connected.
netpol_connect() { kubectl -n "${1%/*}" exec "${1#*/}" -- /agnhost connect "$2" --timeout=3s 2>&1; }
netpol_reaches() { netpol_connect "$1" "$2" > /dev/null; }
# A dropped packet times out; any other failure, a failing exec among them, is not the policy's.
netpol_blocked() { netpol_connect "$1" "$2" | grep -qx TIMEOUT; }

# check_network_policies: the management cluster enforces the chart's NetworkPolicies. A pod
# elsewhere reaches the controller's webhook and metrics ports and not its health port, and a pod
# labelled as a token Job reaches Proxmox VE's API and nothing else.
check_network_policies() {
    new_namespace kubectl e2e-netpol
    netpol_probe e2e-netpol probe
    controller_ip=$(kubectl -n kubehenge-system get pod -l app.kubernetes.io/name=kubehenge-controller -o jsonpath='{.items[0].status.podIP}')
    [ -n "${controller_ip}" ] || fail "the controller has no pod address"
    token_jobs=false
    if kubectl -n kubehenge-system get networkpolicy kubehenge-token-job > /dev/null 2>&1; then
        token_jobs=true
        netpol_probe kubehenge-system e2e-token-job app.kubernetes.io/name=kubehenge-token-job
    fi
    until_true 120 "a pod elsewhere reaches the controller's webhook port" netpol_reaches e2e-netpol/probe "${controller_ip}:9443"
    until_true 120 "a pod elsewhere reaches the controller's metrics port" netpol_reaches e2e-netpol/probe "${controller_ip}:8443"
    until_true 120 "the policy keeps a pod elsewhere from the controller's health port" netpol_blocked e2e-netpol/probe "${controller_ip}:8081"
    if [ "${token_jobs}" = true ]; then
        pve_url=$(kubectl -n kubehenge-system get deployment/kubehenge-controller -o json |
            jq -r '.spec.template.spec.containers[0].env[] | select(.name == "KUBEHENGE_PROXMOX_URL") | .value')
        pve=${pve_url#*://}
        pve=${pve%%/*}
        case ${pve} in
            \[*\]:*) ;;
            \[*) pve="${pve}:443" ;;
            *:*) ;;
            *) pve="${pve}:443" ;;
        esac
        until_true 120 "a token Job reaches Proxmox VE's API at ${pve}" netpol_reaches kubehenge-system/e2e-token-job "${pve}"
        until_true 120 "the policy keeps a token Job from the controller" netpol_blocked kubehenge-system/e2e-token-job "${controller_ip}:9443"
        kubectl -n kubehenge-system delete pod e2e-token-job --wait=false
    fi
    kubectl -n kubehenge-system rollout status deployment/kubehenge-controller --timeout=10s > /dev/null ||
        fail "the controller stopped; the timeout was not the policy's"
    kubectl delete namespace e2e-netpol --wait=false
}

check_capmox_privileges() {
    creds=$(kubectl get secret --all-namespaces -l cluster.x-k8s.io/provider=infrastructure-proxmox -o json |
        jq -c '.items[] | select(.metadata.name == "capmox-manager-credentials") | .data | map_values(@base64d)')
    [ -n "${creds}" ] || fail 'capmox has no credentials secret'
    capmox_url=$(printf '%s' "${creds}" | jq -r .url)
    [ -n "${capmox_url}" ] || fail 'capmox has no Proxmox VE URL'
    capmox_token=$(printf '%s' "${creds}" | jq -r .token)
    capmox_secret=$(printf '%s' "${creds}" | jq -r .secret)
    capmox_auth="Authorization: PVEAPIToken=${capmox_token}=${capmox_secret}"
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    capmox_get() { curl -sS --fail ${curl_ca} -H "${capmox_auth}" "${capmox_url}/api2/json/$1"; }
    nodes=$(capmox_get nodes | jq '.data | length')
    [ "${nodes}" -ge 1 ] || fail 'capmox cannot see the Proxmox VE nodes'
    # What capmox does: create VMs in the workload pool and clone from the template pool.
    workload_pool=$(jq -r .workload_pool "${work}/objects.json")
    template_pool=$(jq -r .template_pool "${work}/objects.json")
    capmox_get "access/permissions?path=/pool/${workload_pool}" |
        jq -e '[.data[] | has("VM.Allocate") and has("VM.Config.Disk")] | any' > /dev/null ||
        fail 'capmox cannot create VMs in the workload pool'
    capmox_get "access/permissions?path=/pool/${template_pool}" |
        jq -e '[.data[] | has("VM.Clone")] | any' > /dev/null ||
        fail 'capmox cannot clone templates'
    users=$(capmox_get access/users | jq '.data | length')
    [ "${users}" = 0 ] || fail 'capmox can see Proxmox VE users'
    for vmid in $(jq -r '.vm_ids[]' "${work}/objects.json"); do
        capmox_get cluster/resources?type=vm | jq -e --argjson id "${vmid}" '[.data[] | select(.vmid == $id)] | length == 0' > /dev/null ||
            fail "capmox can see management VM ${vmid}"
    done
}

# check_template_builder_privileges: the weekly template build's own API token, while the build is
# on, may build and delete templates in the template pool and nothing in the clusters' pool, and
# sees neither users nor the management cluster's VMs.
check_template_builder_privileges() {
    if absent kubectl -n kubehenge-system get secret kubehenge-template-builder; then
        echo 'the weekly template build is off'
        return
    fi
    builder_token=$(kubectl -n kubehenge-system get secret kubehenge-template-builder -o jsonpath='{.data.token}' | base64 -d)
    [ -n "${builder_token}" ] || fail 'the template build has no API token'
    endpoint=$(jq -r .endpoint "${work}/objects.json")
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    builder_get() { curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${builder_token}" "${endpoint}/api2/json/$1"; }
    template_pool=$(jq -r .template_pool "${work}/objects.json")
    workload_pool=$(jq -r .workload_pool "${work}/objects.json")
    builder_get "access/permissions?path=/pool/${template_pool}" |
        jq -e '[.data[] | has("VM.Allocate") and has("VM.GuestAgent.Unrestricted") and has("VM.PowerMgmt")] | any' > /dev/null ||
        fail 'the template build cannot build templates in the template pool'
    template_storage=$(jq -r .template_storage "${work}/objects.json")
    builder_get "access/permissions?path=/storage/${template_storage}" |
        jq -e '[.data[] | has("Datastore.AllocateSpace")] | any' > /dev/null ||
        fail "the template build cannot make disks on ${template_storage}"
    builder_get "access/permissions?path=/pool/${workload_pool}" |
        jq -e '[.data[] | has("VM.Allocate") or has("VM.Clone") or has("VM.PowerMgmt")] | any | not' > /dev/null ||
        fail "the template build may change the clusters' VMs"
    users=$(builder_get access/users | jq '.data | length')
    [ "${users}" = 0 ] || fail 'the template build can see Proxmox VE users'
    for vmid in $(jq -r '.vm_ids[]' "${work}/objects.json"); do
        builder_get cluster/resources?type=vm | jq -e --argjson id "${vmid}" '[.data[] | select(.vmid == $id)] | length == 0' > /dev/null ||
            fail "the template build can see management VM ${vmid}"
    done
}

destroy_and_check_nothing_left() {
    rm -f "${dir}/talosconfig"
    endpoint=$(jq -r .endpoint "${work}/objects.json")
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    pve() { curl -sS --fail ${curl_ca} -H "Authorization: PVEAPIToken=${TF_VAR_proxmox_api_token}" "${endpoint}/api2/json/$1"; }
    # shellcheck disable=SC2086 # curl_ca is empty or one option and its argument.
    pve_put() { curl -sS --fail ${curl_ca} -X PUT -H "Authorization: PVEAPIToken=${TF_VAR_proxmox_api_token}" -d "$2" "${endpoint}/api2/json/$1" > /dev/null; }

    # Proxmox VE refuses to destroy a protected VM, and the module protects each of its VMs. The
    # destroy goes as docs/uninstalling.md says: protection lifted on each VM first.
    step "the module's VMs are protected, lifted before the destroy"
    # Resources only: the node VMs' precondition results under .checks name the same mode and type.
    "${tofu}" -chdir="${dir}" show -json |
        jq -r '.values.root_module | .. | objects | select(.mode? == "managed" and .type? == "proxmox_virtual_environment_vm") | .values.vm_id' > "${work}/module-vms"
    [ -s "${work}/module-vms" ] || fail "the state holds no VM of the module"
    pve cluster/resources?type=vm > "${work}/resources"
    while read -r vmid; do
        node=$(jq -r --argjson id "${vmid}" '.data[] | select(.vmid == $id) | .node' "${work}/resources")
        [ -n "${node}" ] || fail "VM ${vmid} of the state is not on Proxmox VE"
        pve "nodes/${node}/qemu/${vmid}/config" | jq -e '.data.protection == 1' > /dev/null || fail "VM ${vmid} is not protected"
        pve_put "nodes/${node}/qemu/${vmid}/config" protection=0
    done < "${work}/module-vms"
    "${tofu}" -chdir="${dir}" destroy -input=false -auto-approve

    step "nothing left on Proxmox VE"
    for vmid in $(jq -r '.vm_ids[]' "${work}/objects.json"); do
        pve cluster/resources?type=vm | jq -e --argjson id "${vmid}" '[.data[] | select(.vmid == $id)] | length == 0' > /dev/null ||
            fail "VM ${vmid} is still there"
    done
    for pool in $(jq -r '.pools[]' "${work}/objects.json"); do
        pve pools | jq -e --arg p "${pool}" '[.data[] | select(.poolid == $p)] | length == 0' > /dev/null || fail "pool ${pool} is still there"
    done
    for user in $(jq -r '.users[]' "${work}/objects.json"); do
        pve access/users | jq -e --arg u "${user}" '[.data[] | select(.userid == $u)] | length == 0' > /dev/null || fail "user ${user} is still there"
    done
    for group in $(jq -r '.groups[]' "${work}/objects.json"); do
        pve access/groups | jq -e --arg g "${group}" '[.data[] | select(.groupid == $g)] | length == 0' > /dev/null || fail "group ${group} is still there"
    done
    for role in $(jq -r '.roles[]' "${work}/objects.json"); do
        pve access/roles | jq -e --arg r "${role}" '[.data[] | select(.roleid == $r)] | length == 0' > /dev/null || fail "role ${role} is still there"
    done
    for image in $(jq -r '.images | to_entries[] | "\(.key)=\(.value | split(":")[0])"' "${work}/objects.json"); do
        node=${image%%=*} storage=${image#*=}
        pve "nodes/${node}/storage/${storage}/content?content=import" |
            jq -e '[.data[] | select(.volid | test(":import/talos-"))] | length == 0' > /dev/null ||
            fail "a Talos image is still on storage ${storage} of node ${node}"
    done
}
