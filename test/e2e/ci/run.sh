#!/bin/sh
set -eu

work=$(readlink -f "${1:?usage: $0 <work directory> <test>}")
test=${2:?usage: $0 <work directory> <test>}
# Where the lanes that run on the runner leave the log scan they make before their teardown.
KUBEHENGE_E2E_SCAN_DIR=${work}/scan-in-lane
export KUBEHENGE_E2E_SCAN_DIR
lane_clear() {
    if [ -s "${work}/kubeconfig.yaml" ] && kubectl --kubeconfig "${work}/kubeconfig.yaml" get --raw /readyz > /dev/null 2>&1; then
        lane_left=$(kubectl --kubeconfig "${work}/kubeconfig.yaml" get clusters.cluster.x-k8s.io -A \
            -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name} {end}')
        if [ -n "${lane_left}" ]; then
            echo "the lane's next test would start beside the clusters ${lane_left}" >&2
            return 1
        fi
    fi
    lane_left=$(docker exec kubehenge-e2e-pve pvesh get /cluster/resources --type vm --output-format json |
        jq -j '.[] | select((.template // 0) == 0 and (.name | startswith("kubehenge-") | not)) | "\(.name) "')
    if [ -n "${lane_left}" ]; then
        echo "the lane's next test would start beside the VMs ${lane_left}" >&2
        return 1
    fi
}
# A lane of two tests (test/e2e/ci/scope.sh) runs each in turn on this Proxmox VE and stops at the
# first that fails, naming it in <work directory>/failed-test.
case "${test}" in
    *,*)
        lane=${test}
        lane_first=${lane%%,*}
        for lane_test in $(printf '%s' "${lane}" | tr , ' '); do
            lane_status=0
            # shellcheck disable=SC2310 # its refusal, which it explains, fails the test before it.
            if [ "${lane_test}" != "${lane_first}" ] && ! lane_clear; then
                lane_test=${lane_first}
                lane_status=1
            fi
            if [ "${lane_status}" = 0 ]; then
                echo "== ${lane_test}, in the lane ${lane}"
                KUBEHENGE_E2E_LANE=${lane} sh "$0" "${work}" "${lane_test}" || lane_status=$?
            fi
            if [ "${lane_status}" != 0 ]; then
                printf '%s\n' "${lane_test}" > "${work}/failed-test"
                echo "${lane_test} failed, in the lane ${lane}" >&2
                exit "${lane_status}"
            fi
        done
        exit 0
        ;;
    *) ;;
esac
# shellcheck source=variant.sh
. "$(dirname "$0")/variant.sh"
# shellcheck disable=SC2310 # its refusal, which it explains, ends the run.
settings=$(variant "${test}") || exit 2
eval "${settings}"
test=${test%%+*}
case "${test}" in
    management-cluster | management-cluster-upgrade | appliance | appliance-upgrade | management-grow | kubeadm | rke2 | k3s | talos) ;;
    rke2-etcd | rke2-machines | k3s-etcd | k3s-machines) ;;
    kubeadm-addons-a | kubeadm-addons-b | kubeadm-addons-c) ;;
    rke2-addons-a | rke2-addons-b | rke2-addons-c | rke2-addons-d) ;;
    k3s-addons-a | k3s-addons-b | talos-addons-a | talos-addons-b | talos-addons-c) ;;
    rancher | cluster-mesh | node-image-refresh | autoscaler) ;;
    control-plane-ha | two-nodes | change-mix) ;;
    offline-templates | templates-talos | templates-os-a | templates-os-b | host-networks) ;;
    *)
        echo "unknown test ${test}" >&2
        exit 2
        ;;
esac
repo=$(readlink -f "$(dirname "$0")/../../..")
# shellcheck source=/dev/null
. "${work}/env"
[ "${test}" != two-nodes ] || export KUBEHENGE_E2E_VNET=khvnet
if [ "${test}" = two-nodes ] || [ -n "${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    sh "${repo}/test/e2e/ci/second-node.sh" "${work}"
    # shellcheck source=/dev/null
    . "${work}/env"
fi
if [ "${test}" = two-nodes ]; then
    : "${KUBEHENGE_E2E_NODES:?}" "${KUBEHENGE_E2E_SHARED_STORAGE:?}"
    TF_VAR_proxmox_nodes=$(printf '%s' "${KUBEHENGE_E2E_NODES}" | jq -Rc 'split(",")')
    export TF_VAR_proxmox_nodes TF_VAR_datastore="${KUBEHENGE_E2E_SHARED_STORAGE}" KUBEHENGE_E2E_BOOTSTRAP_STORAGE="${KUBEHENGE_E2E_SHARED_STORAGE}"
    export KUBEHENGE_E2E_API_FALLBACK_URL=https://172.21.99.4:8006
    TF_VAR_proxmox_fallback_endpoints=$(jq -cn --arg u "${KUBEHENGE_E2E_API_FALLBACK_URL}" '[$u]')
    export TF_VAR_proxmox_fallback_endpoints TF_VAR_proxmox_ha=true
fi
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}" "${KUBEHENGE_PROXMOX_CA:?}" "${KUBEHENGE_E2E_NODE:?}"
: "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_REGISTRY:?}"

egress=${KUBEHENGE_E2E_EGRESS:-}
if [ -n "${egress}" ]; then
    trap 'sh "${repo}/test/e2e/ci/egress.sh" stop "${work}"' EXIT
    sh "${repo}/test/e2e/ci/egress.sh" start "${work}" "${egress}"
    # shellcheck source=/dev/null
    . "${work}/egress/env"
    if [ -n "${KUBEHENGE_E2E_SITE_CA:-}" ]; then
        TF_VAR_site_ca=$(cat "${KUBEHENGE_E2E_SITE_CA}" "${KUBEHENGE_E2E_STORE_CA:?egress.sh exports it with the Site CA}")
        export TF_VAR_site_ca
    fi
    if [ -n "${KUBEHENGE_E2E_PROXY_URL:-}" ]; then
        proxy_ca=
        [ -z "${KUBEHENGE_E2E_PROXY_CA:-}" ] || proxy_ca=$(cat "${KUBEHENGE_E2E_PROXY_CA}")
        proxy_url=${KUBEHENGE_E2E_PROXY_URL}
        if [ -n "${KUBEHENGE_E2E_PROXY_USER:-}" ]; then
            proxy_url=http://${KUBEHENGE_E2E_PROXY_USER}:$(jq -rRs '@uri' "${KUBEHENGE_E2E_PROXY_PASSWORD_FILE:?}")@${KUBEHENGE_E2E_PROXY_URL#http://}
        fi
        TF_VAR_proxy=$(jq -cn --arg u "${proxy_url}" --arg n "${KUBEHENGE_E2E_NO_PROXY:?}" --arg ca "${proxy_ca}" \
            '{url: $u, no_proxy: $n, ca_bundle: $ca}')
        export TF_VAR_proxy
    fi
    if [ -n "${KUBEHENGE_E2E_TIME_SERVER:-}" ]; then
        TF_VAR_time_servers=$(jq -cn --arg t "${KUBEHENGE_E2E_TIME_SERVER}" '[$t]')
        export TF_VAR_time_servers
    fi
fi

# shellcheck source=templates.sh
. "${repo}/test/e2e/ci/templates.sh"
kubernetes_versions "${repo}"
# shellcheck source=change-mix-draw.sh
. "${repo}/test/e2e/ci/change-mix-draw.sh"
if [ "${test}" = change-mix ]; then
    change_mix_seed
    change_mix_draw "${mix_seed}"
    KUBEHENGE_E2E_CHANGE_SEED=${mix_seed}
    export KUBEHENGE_E2E_CHANGE_SEED
    echo "change-mix: seed ${mix_seed}, ${mix_distribution}, changes: ${mix_changes}"
fi
built=false
if [ -s "${work}/build/controller-digest" ]; then
    built=true
    mkdir -p "${repo}/dist"
    cp "${work}/build/kubehenge" "${repo}/dist/kubehenge"
    chmod +x "${repo}/dist/kubehenge"
fi
pinned() {
    awk -v minor="${2%.*}." -v build="+$1" \
        'index($1, minor) == 1 && index($1, build) { print $1 }' "${repo}/pkg/provisioner/releasepins.txt" |
        sort -V | tail -n 1 | grep . || {
        echo "pkg/provisioner/releasepins.txt pins no $1 release of $2's minor version" >&2
        return 1
    }
}
rke2_from=$(pinned rke2 "${from}")
rke2_to=$(pinned rke2 "${to}")
k3s_from=$(pinned k3s "${from}")
k3s_to=$(pinned k3s "${to}")
if [ "${test%-addons-?}" = talos ] || [ "${mix_distribution:-}" = talos ]; then
    talos_to=$(sed -n 's/^\(const \)\{0,1\}[[:space:]]*DefaultTalosVersion = "\(v[^"]*\)".*/\2/p' "${repo}/pkg/templates/plan.go")
    [ -n "${talos_to}" ] || {
        echo "pkg/templates/plan.go names no DefaultTalosVersion" >&2
        exit 1
    }
    talos_from=${KUBEHENGE_E2E_TALOS_FROM:-$(awk 'NF && !/^#/ { sub(/ #.*/, ""); if (NF == 5) print $1 }' \
        "${repo}/pkg/provisioner/releasepins.txt" | sort -V -u |
        awk -v to="${talos_to}" '$1 == to { found = 1; exit } { last = $1 } END { if (found && last != "") print last }')}
    [ -n "${talos_from}" ] || {
        echo "pkg/provisioner/releasepins.txt pins no Talos release before ${talos_to}" >&2
        exit 1
    }
fi

# Every template line in a VM with no network device needs Proxmox VE alone, no management cluster.
if [ "${test}" = offline-templates ]; then
    [ "${built}" = true ] || make -s -C "${repo}" build
    exec sh "${repo}/test/e2e/ci/offline.sh" "${work}"
fi

# The installer against the node's networks needs Proxmox VE alone too.
if [ "${test}" = host-networks ]; then
    make -s -C "${repo}" dist VERSION=0.0.1 > /dev/null
    # Proxmox VE's container runs on the runner's kernel and cannot load a module itself.
    sudo modprobe openvswitch
    docker exec kubehenge-e2e-pve sh -c 'rm -rf /root/kubehenge && mkdir -p /root/kubehenge/test /root/kubehenge/scripts'
    docker cp "${repo}/test/e2e" kubehenge-e2e-pve:/root/kubehenge/test/e2e
    docker cp "${repo}/appliance" kubehenge-e2e-pve:/root/kubehenge/appliance
    docker cp "${repo}/dist/kubehenge_0.0.1_linux_amd64.tar.gz" kubehenge-e2e-pve:/root/kubehenge/
    exec docker exec kubehenge-e2e-pve sh /root/kubehenge/test/e2e/host-networks.sh \
        /root/kubehenge/kubehenge_0.0.1_linux_amd64.tar.gz
fi

# The templates test needs Proxmox VE and the pool the module would make, no management cluster.
case "${test}" in
    templates-*)
        # shellcheck disable=SC2310 # the pool may exist already.
        pve pvesh create /pools --poolid kubehenge-templates > /dev/null 2>&1 || true
        export KUBEHENGE_E2E_POOL=kubehenge-templates KUBEHENGE_E2E_TEMPLATES_PART="${test#templates-}"
        exec make -C "${repo}" OUTPUT_SYNC=none e2e-templates
        ;;
    *) ;;
esac

mkdir -p "${work}/mgmt"
make -s -C "${repo}" capi-operator-chart providers
export TF_CLI_CONFIG_FILE="${repo}/dist/cache/providers/tofu.tfrc"
# OpenTofu reads only the root module's lock, so the module's own checks the providers.
cp "${repo}/test/e2e/ci/main.tf" "${repo}/management-cluster/.terraform.lock.hcl" "${work}/mgmt/"
export TF_VAR_repository="${repo}" TF_VAR_proxmox_api_token="${KUBEHENGE_PROXMOX_TOKEN}" TF_VAR_proxmox_endpoint="${KUBEHENGE_PROXMOX_URL}"
TF_VAR_refresh_weekday=$(LC_ALL=C date -u -d '+3 days' +%a)
export TF_VAR_refresh_weekday
TF_VAR_proxmox_ca_certificate=$(cat "${KUBEHENGE_PROXMOX_CA}")
# OpenTofu's Proxmox VE provider trusts only the system's CAs and takes none of its own.
for bundle in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt; do
    [ -f "${bundle}" ] && break
done
cat "${bundle}" "${KUBEHENGE_PROXMOX_CA}" > "${work}/ca-bundle.pem"
export SSL_CERT_FILE="${work}/ca-bundle.pem"

node_os=
[ -z "${KUBEHENGE_E2E_NODE_OS:-}" ] || node_os="--node-os ${KUBEHENGE_E2E_NODE_OS}"
# A template needs only Proxmox VE and the template pool, which the apply makes in its first
# seconds, so the ones a test needs are made while the management cluster comes up.
templates=
# How many of them are kubeadm's, RKE2's or k3s's, each of whose builds proves, through Proxmox
# VE, that its guest agent hands out the node's boot log.
case "${test}" in
    talos | talos-addons-?) boot_log_builds=0 ;;
    kubeadm) boot_log_builds=2 ;;
    change-mix)
        if [ "${mix_distribution}" = talos ]; then boot_log_builds=0; else boot_log_builds=1; fi
        ;;
    *) boot_log_builds=1 ;;
esac
# node-image-refresh's test makes its Rocky Linux template, its second, only once the refresh's runs
# are done, which then build none of their own: each takes 8 to 9 minutes, and nothing checks them.
if [ "${test}" = node-image-refresh ]; then
    export KUBEHENGE_E2E_ROCKY_TEMPLATE="sh '${repo}/test/e2e/ci/templates.sh' made '${work}' 2 k3s --node-os rocky-10"
fi
case "${test}" in
    rke2* | k3s* | kubeadm* | talos* | rancher | cluster-mesh | node-image-refresh | autoscaler | control-plane-ha | two-nodes | change-mix)
        [ "${built}" = true ] || make -s -C "${repo}" build
        {
            waited=0
            until docker exec kubehenge-e2e-pve pvesh get /pools/kubehenge-templates > /dev/null 2>&1; do
                if [ "${waited}" -ge 1200 ]; then
                    echo "the apply made no pool kubehenge-templates in 20 minutes"
                    exit 1
                fi
                sleep 5
                waited=$((waited + 5))
            done
            lane_baked=$(baked "${KUBEHENGE_E2E_LANE:-${test}}")
            templates_of "${test}" > "${work}/templates.txt"
            while read -r options; do
                case "${options}" in
                    talos*) this=0 ;;
                    *) this=$(printf '%s\n' "${lane_baked}" | grep -nxF -- "${options}" | cut -d: -f1) ;;
                esac
                [ "${test}-${this}" != node-image-refresh-2 ] || continue
                if grep -qxF -- "${options}" "${work}/templates-made" 2> /dev/null; then
                    echo "template ${options} made for the lane's earlier test"
                    continue
                fi
                # shellcheck disable=SC2086 # one option or argument per word
                made "${this}" ${options}
            done < "${work}/templates.txt"
        } > "${work}/templates.log" 2>&1 &
        templates=$!
        ;;
    *) ;;
esac
templates_made() {
    [ -n "${templates}" ] || return 0
    # shellcheck disable=SC2310 # the status is reported here, with the log of what failed.
    if ! wait "${templates}"; then
        cat "${work}/templates.log" >&2
        echo "the templates were not made" >&2
        exit 1
    fi
    cat "${work}/templates.log"
    checked=$(grep -c 'hands out its boot log and cloud-init.s output through the guest agent$' "${work}/templates.log" || true)
    restored=$(grep -c -e '^template .* restored from the cache as VM ' -e "^template .* made for the lane's earlier test$" "${work}/templates.log" || true)
    boot_log_builds=$((boot_log_builds - restored))
    if [ "${checked}" -lt "${boot_log_builds}" ]; then
        echo "${checked} of the ${boot_log_builds} node templates were seen handing out their boot logs" >&2
        exit 1
    fi
    sed 's/ *$//' "${work}/templates.txt" >> "${work}/templates-made"
    # The controller offers a template made here, outside it, only at its next look, and the API server
    # refuses a cluster on a template it does not offer yet. node-image-refresh makes its second later.
    while read -r options; do
        case "${KUBEHENGE_E2E_ROCKY_TEMPLATE:-}" in *" ${options}") continue ;; *) ;; esac
        waited=0
        # shellcheck disable=SC2086,SC2310 # one option or argument per word, a failed read is a retry
        until offered ${options}; do
            if [ "${waited}" -ge 180 ]; then
                echo "the class does not offer the template ${options} after 3 minutes" >&2
                exit 1
            fi
            sleep 5
            waited=$((waited + 5))
        done
    done < "${work}/templates.txt"
}

offered() {
    offered_class=kubehenge-$1 offered_os='' offered_version=''
    shift
    while [ "$#" -ge 2 ]; do
        case "$1" in
            --node-os) offered_os=$2 ;;
            --kubernetes-version | --talos-version) offered_version=${2#v} ;;
            *) ;;
        esac
        shift 2
    done
    kubectl -n kubehenge-system get clusterclass "${offered_class}" -o json 2> /dev/null |
        jq -e --arg os "${offered_os}" --arg v "${offered_version}" '
            ([.spec.variables[]? | select(.name == "nodeOS") | .schema.openAPIV3Schema.default | "\(.family)-\(.release)"] | first // "") as $default
            | (if $os == "" then $default else $os end) as $os
            | .metadata.annotations // {}
            | if .["kubehenge.dev/kubeadm-versions"] then .["kubehenge.dev/kubeadm-versions"] | fromjson | .[$os] // [] | map(ltrimstr("v")) | index($v)
              elif .["kubehenge.dev/talos-templates"] then .["kubehenge.dev/talos-templates"] | split(",") | map(ltrimstr("v")) | if $v == "" then length > 0 else index($v) end
              else .["kubehenge.dev/node-os-templates"] // "" | split(",") | index($os) end' > /dev/null
}

if [ "${built}" = true ]; then
    TF_VAR_controller_image=ghcr.io/kubehenge/kubehenge@$(cat "${work}/build/controller-digest")
else
    TF_VAR_controller_image=ghcr.io/kubehenge/kubehenge@$(make -s -C "${repo}" image \
        IMAGE="${KUBEHENGE_E2E_REGISTRY}/kubehenge/kubehenge" KO_FLAGS=--insecure-registry | sed -n 's/.*@//p')
fi
export TF_VAR_proxmox_ca_certificate TF_VAR_controller_image
case "${TF_VAR_controller_image}" in
    *@)
        echo "the controller image was not pushed" >&2
        exit 1
        ;;
    *) ;;
esac
if [ "${built}" != true ]; then
    make -s -C "${repo}" capmox-image CAPMOX_IMAGE="${KUBEHENGE_E2E_REGISTRY}/kubehenge/cluster-api-provider-proxmox" \
        KO_FLAGS=--insecure-registry > /dev/null
    make -s -C "${repo}" helm-addon-image HELM_ADDON_IMAGE="${KUBEHENGE_E2E_REGISTRY}/kubehenge/cluster-api-addon-provider-helm" \
        KO_FLAGS=--insecure-registry > /dev/null
    make -s -C "${repo}" proxmox-csi-image PROXMOX_CSI_IMAGE="${KUBEHENGE_E2E_REGISTRY}/kubehenge/proxmox-csi-controller" \
        KO_FLAGS=--insecure-registry > /dev/null
fi

case "${test}+${KUBEHENGE_E2E_CNI:-}" in
    kubeadm-addons-a+calico | k3s-addons-b+calico | talos-addons-a+calico | rke2-addons-b+cilium | two-nodes+*) : "${KUBEHENGE_E2E_MANAGEMENT_MEMORY:=3584}" ;;
    *) ;;
esac
if [ -n "${KUBEHENGE_E2E_MANAGEMENT_MEMORY:-}" ]; then
    export TF_VAR_node_memory_mb="${KUBEHENGE_E2E_MANAGEMENT_MEMORY}"
    echo "the management node has ${TF_VAR_node_memory_mb} MiB of memory"
fi
# The workload nodes of the tests in balloon_tests give memory back through their balloons too,
# down to what the sizing figures say they need (room.sh). shellcheck source=room.sh
# shellcheck source=room.sh
. "${repo}/test/e2e/ci/room.sh"
case " ${balloon_tests} " in
    *" ${test} "*) export KUBEHENGE_E2E_BALLOON_FILE="${RUNNER_TEMP:-/tmp}/balloon.txt" ;;
    *) ;;
esac
# Talos keeps its page cache, so the management node gives memory back only through its balloon.
export TF_VAR_node_memory_min_mb="${KUBEHENGE_E2E_MANAGEMENT_MEMORY_MIN:-3584}"
# Cluster API reaches an IPv6 API address only from a management cluster with IPv6 (main.tf).
case "${KUBEHENGE_E2E_IP_FAMILIES:-}" in
    IPv6,*) export TF_VAR_ipv6=true ;;
    *) ;;
esac

e2e() { make -C "${repo}" OUTPUT_SYNC=none "$@"; }

case "${test}" in
    management-cluster)
        export KUBEHENGE_E2E_LOCAL_STORAGE=local
        export TF_VAR_mtu=1450
        exec sh "${repo}/test/e2e/management-cluster.sh" "${work}/mgmt" sh -ec '
            KUBEHENGE_E2E_CONTROLLER_TOKEN=$(kubectl -n kubehenge-system get secret kubehenge-proxmox \
                -o jsonpath="{.data.token}" | base64 -d)
            export KUBEHENGE_E2E_CONTROLLER_TOKEN
            make -C "$1" OUTPUT_SYNC=none e2e-volumes' sh "${repo}"
        ;;
    management-cluster-upgrade | management-grow)
        exec sh "${repo}/test/e2e/${test}.sh" "${work}/mgmt"
        ;;
    appliance)
        # Three releases of the tree under test, to install the first and upgrade to the others,
        # through the appliance's own updater and through install.sh.
        make -s -C "${repo}" build > /dev/null
        release_key=$("${repo}/dist/kubehenge" release keygen "${work}/release.key")
        for version in 0.0.1 0.0.2 0.0.3; do
            make -s -C "${repo}" dist VERSION="${version}" RELEASE_PUBLIC_KEYS="${release_key}" > /dev/null
        done
        jq -n --arg image "${TF_VAR_controller_image}" '{
            nodes: ["pve"], imageDatastore: "local", vmDatastore: "local", bootstrapDatastore: "local",
            bridge: "vmbr0", nodeAddresses: ["172.20.99.11/24"], apiAddress: "172.20.99.10",
            gateway: "172.20.99.1", dnsServers: ["172.20.99.1"],
            workloadDatastores: ["local"], workloadBridges: ["vmbr0"],
            registryMirrors: {"ghcr.io": ["http://172.21.99.3:5000"]}, controllerImage: $image,
            offerHARules: true, extraClusterNamespaces: ["e2e-team"], apiAuditLog: true
        }' > "${work}/appliance-settings.json"
        if [ -n "${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
            jq '.nodeAddresses = ["172.20.99.11/24", "172.20.99.12/24", "172.20.99.13/24"]' "${work}/appliance-settings.json" > "${work}/appliance-settings.new"
            mv "${work}/appliance-settings.new" "${work}/appliance-settings.json"
        fi
        pve=kubehenge-e2e-pve
        later_ca=
        store_ca=
        if [ -n "${KUBEHENGE_E2E_SITE_CA:-}" ]; then
            if [ "${egress}" = tls-inspection-recovery ]; then
                later_ca=/root/kubehenge/site-ca.pem
                store_ca=/root/kubehenge/store-ca.pem
            else
                jq --rawfile ca "${KUBEHENGE_E2E_SITE_CA}" '. + {siteCA: $ca}' "${work}/appliance-settings.json" > "${work}/appliance-settings.new"
                mv "${work}/appliance-settings.new" "${work}/appliance-settings.json"
            fi
        fi
        if [ -n "${KUBEHENGE_E2E_PROXY_URL:-}" ]; then
            jq --arg url "${KUBEHENGE_E2E_PROXY_URL}" --arg user "${KUBEHENGE_E2E_PROXY_USER:-}" \
                --arg noProxy "${KUBEHENGE_E2E_NO_PROXY}" \
                --rawfile ca "${KUBEHENGE_E2E_PROXY_CA:-/dev/null}" --rawfile pw "${KUBEHENGE_E2E_PROXY_PASSWORD_FILE:-/dev/null}" '
                . + {proxy: ({url: $url, noProxy: ($noProxy | split(","))}
                    + (if $user != "" then {user: $user, password: $pw} else {} end)
                    + (if $ca != "" then {caBundle: $ca} else {} end))}' \
                "${work}/appliance-settings.json" > "${work}/appliance-settings.new"
            mv "${work}/appliance-settings.new" "${work}/appliance-settings.json"
        fi
        if [ -n "${KUBEHENGE_E2E_TIME_SERVER:-}" ]; then
            jq --arg t "${KUBEHENGE_E2E_TIME_SERVER}" '. + {timeServers: [$t]}' "${work}/appliance-settings.json" > "${work}/appliance-settings.new"
            mv "${work}/appliance-settings.new" "${work}/appliance-settings.json"
        fi
        docker exec "${pve}" sh -c 'rm -rf /root/kubehenge && mkdir -p /root/kubehenge/test /root/kubehenge/scripts'
        docker cp "${repo}/test/e2e" "${pve}:/root/kubehenge/test/e2e"
        docker cp "${repo}/scripts/fetch.sh" "${pve}:/root/kubehenge/scripts/fetch.sh"
        docker cp "${repo}/appliance" "${pve}:/root/kubehenge/appliance"
        [ -z "${later_ca}" ] || docker cp "${KUBEHENGE_E2E_SITE_CA}" "${pve}:${later_ca}"
        [ -z "${store_ca}" ] || docker cp "${KUBEHENGE_E2E_STORE_CA:?egress.sh exports it with the Site CA}" "${pve}:${store_ca}"
        runner_kubectl=$(command -v kubectl)
        docker cp "${runner_kubectl}" "${pve}:/usr/local/bin/kubectl"
        for version in 0.0.1 0.0.2 0.0.3; do
            docker cp "${repo}/dist/kubehenge_${version}_linux_amd64.tar.gz" "${pve}:/root/kubehenge/"
        done
        docker cp "${work}/appliance-settings.json" "${pve}:/root/kubehenge/settings.json"
        docker cp "${work}/release.key" "${pve}:/root/kubehenge/release.key"
        appliance_status=0
        docker exec -e KUBEHENGE_E2E_LOG_SCAN -e KUBEHENGE_E2E_APPLIANCE_ID=900 -e KUBEHENGE_E2E_APPLIANCE_ADDRESS=172.20.99.40/24 \
            -e KUBEHENGE_E2E_GATEWAY="${KUBEHENGE_E2E_GATEWAY}" -e KUBEHENGE_E2E_DNS="${KUBEHENGE_E2E_DNS}" \
            -e KUBEHENGE_E2E_STORAGE=local -e KUBEHENGE_E2E_S3_ADDRESS=172.20.99.1 \
            -e KUBEHENGE_E2E_RECREATE="${KUBEHENGE_E2E_RECREATE:-}" -e KUBEHENGE_E2E_DEAD_HOST="${KUBEHENGE_E2E_DEAD_HOST:-}" -e KUBEHENGE_E2E_EGRESS="${egress}" \
            -e KUBEHENGE_E2E_SITE_CA_LATER="${later_ca}" -e KUBEHENGE_E2E_STORE_CA="${store_ca}" \
            -e KUBEHENGE_E2E_RELEASE_KEY=/root/kubehenge/release.key \
            -e KUBEHENGE_E2E_KEEP=/root/kubehenge/management \
            "${pve}" sh /root/kubehenge/test/e2e/appliance.sh \
            /root/kubehenge/kubehenge_0.0.1_linux_amd64.tar.gz /root/kubehenge/kubehenge_0.0.2_linux_amd64.tar.gz \
            /root/kubehenge/kubehenge_0.0.3_linux_amd64.tar.gz /root/kubehenge/settings.json || appliance_status=$?
        [ "${appliance_status}" = 0 ] || exit "${appliance_status}"
        [ -z "${egress}" ] || sh "${repo}/test/e2e/ci/egress.sh" check "${work}" "${egress}" '172\.20\.99\.40' '172\.20\.99\.1[1-3]'
        exit 0
        ;;
    appliance-upgrade)
        tag=$(curl -sSL --proto '=https' --retry 8 --retry-all-errors -o /dev/null -w '%{url_effective}' \
            https://github.com/kubehenge/kubehenge/releases/latest)
        tag=${tag##*/}
        printf '%s' "${tag}" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || {
            echo "the latest release is tagged ${tag}, not vX.Y.Z" >&2
            exit 1
        }
        published=${tag#v}
        mkdir "${work}/published"
        for asset in install.sh "kubehenge_${published}_linux_amd64.tar.gz" "kubehenge_${published}_SHA256SUMS"; do
            "${repo}/scripts/fetch.sh" "https://github.com/kubehenge/kubehenge/releases/download/${tag}/${asset}" \
                "${work}/published/${asset}"
        done
        (cd "${work}/published" && sha256sum -c --strict --ignore-missing "kubehenge_${published}_SHA256SUMS") || {
            echo "the published release does not have the sums its SHA256SUMS names" >&2
            exit 1
        }
        # install.sh refuses an older release, so the build is the published version's next patch.
        next=${published%.*}.$((${published##*.} + 1))
        make -s -C "${repo}" build > /dev/null
        make -s -C "${repo}" dist VERSION="${next}" > /dev/null
        jq -n '{
            nodes: ["pve"], imageDatastore: "local", vmDatastore: "local", bootstrapDatastore: "local",
            bridge: "vmbr0", nodeAddresses: ["172.20.99.11/24"], apiAddress: "172.20.99.10",
            gateway: "172.20.99.1", dnsServers: ["172.20.99.1"],
            workloadDatastores: ["local"], workloadBridges: ["vmbr0"],
            registryMirrors: {"ghcr.io": ["http://172.21.99.3:5000"]}
        }' > "${work}/appliance-settings.json"
        printf 'e2e-upgrade-md-* 1536\ne2e-upgrade-* 3312\n' > "${KUBEHENGE_E2E_BALLOON_FILE}"
        pve=kubehenge-e2e-pve
        docker exec "${pve}" sh -c 'rm -rf /root/kubehenge && mkdir -p /root/kubehenge/test /root/kubehenge/scripts'
        docker cp "${repo}/test/e2e" "${pve}:/root/kubehenge/test/e2e"
        docker cp "${repo}/scripts/fetch.sh" "${pve}:/root/kubehenge/scripts/fetch.sh"
        docker cp "${repo}/appliance" "${pve}:/root/kubehenge/appliance"
        docker cp "${work}/published/install.sh" "${pve}:/root/kubehenge/published-install.sh"
        docker cp "${work}/published/kubehenge_${published}_linux_amd64.tar.gz" "${pve}:/root/kubehenge/"
        docker cp "${repo}/dist/kubehenge_${next}_linux_amd64.tar.gz" "${pve}:/root/kubehenge/"
        docker cp "${work}/appliance-settings.json" "${pve}:/root/kubehenge/settings.json"
        exec docker exec -e KUBEHENGE_E2E_LOG_SCAN -e KUBEHENGE_E2E_APPLIANCE_ID=900 -e KUBEHENGE_E2E_APPLIANCE_ADDRESS=172.20.99.40/24 \
            -e KUBEHENGE_E2E_GATEWAY="${KUBEHENGE_E2E_GATEWAY}" -e KUBEHENGE_E2E_DNS="${KUBEHENGE_E2E_DNS}" \
            -e KUBEHENGE_E2E_STORAGE=local -e KUBEHENGE_E2E_CONTROLLER_IMAGE="${TF_VAR_controller_image}" \
            -e KUBEHENGE_E2E_NODE -e KUBEHENGE_E2E_BRIDGE -e KUBEHENGE_E2E_ENDPOINT \
            -e KUBEHENGE_E2E_ADDRESSES -e KUBEHENGE_E2E_PREFIX -e KUBEHENGE_E2E_FROM \
            "${pve}" sh /root/kubehenge/test/e2e/appliance-upgrade.sh /root/kubehenge/published-install.sh \
            "/root/kubehenge/kubehenge_${published}_linux_amd64.tar.gz" "/root/kubehenge/kubehenge_${next}_linux_amd64.tar.gz" \
            /root/kubehenge/settings.json
        ;;
    *) export TF_VAR_node_cores=2 ;;
esac

s3=${work}/s3
case "${test}" in
    rke2* | k3s* | kubeadm* | talos* | cluster-mesh) serves_s3=true ;;
    *) serves_s3=false ;;
esac
[ ! -s "${s3}/tls.crt" ] || serves_s3=true
case "${serves_s3}" in
    true)
        mkdir -p "${s3}"
        if [ ! -s "${s3}/tls.crt" ]; then
            openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-e2e-s3-ca \
                -keyout "${s3}/ca.key" -out "${s3}/ca.crt" 2> /dev/null
            openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=kubehenge-e2e-s3 \
                -keyout "${s3}/tls.key" -out "${s3}/tls.csr" 2> /dev/null
            printf 'subjectAltName = IP:%s\nextendedKeyUsage = serverAuth\n' "${KUBEHENGE_E2E_OIDC_ADDRESS:?}" > "${s3}/san.cnf"
            openssl x509 -req -in "${s3}/tls.csr" -CA "${s3}/ca.crt" -CAkey "${s3}/ca.key" -CAcreateserial \
                -CAserial "${s3}/ca.srl" -days 2 -extfile "${s3}/san.cnf" -out "${s3}/tls.crt" 2> /dev/null
        fi
        TF_VAR_backup_targets=$(jq -cn --arg e "https://${KUBEHENGE_E2E_OIDC_ADDRESS}:8333" --rawfile ca "${s3}/ca.crt" \
            '[{name: "e2e", endpoint: $e, bucket: "kubehenge-e2e", prefix: "ci", ca_certificate: $ca},
              {name: "e2e-other", endpoint: $e, bucket: "kubehenge-e2e-other", prefix: "ci", ca_certificate: $ca}]')
        export TF_VAR_backup_targets KUBEHENGE_E2E_BACKUP_TARGET=e2e KUBEHENGE_E2E_BACKUP_OTHER_TARGET=e2e-other
        export KUBEHENGE_E2E_BACKUP_CA="${s3}/ca.crt"
        export KUBEHENGE_E2E_BACKUP_CERT="${s3}/tls.crt" KUBEHENGE_E2E_BACKUP_KEY="${s3}/tls.key"
        ;;
    *) ;;
esac

releases_lane=${KUBEHENGE_E2E_LANE:-$2}
releases_key=$(sh "${repo}/test/e2e/ci/releases.sh" key "${releases_lane}")
if [ -n "${releases_key}" ]; then
    mirror=${work}/mirror
    mkdir -p "${mirror}"
    if [ ! -s "${mirror}/tls.crt" ]; then
        openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-e2e-mirror-ca \
            -keyout "${mirror}/ca.key" -out "${mirror}/ca.crt" 2> /dev/null
        openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=kubehenge-e2e-mirror \
            -keyout "${mirror}/tls.key" -out "${mirror}/tls.csr" 2> /dev/null
        printf 'subjectAltName = IP:%s\nextendedKeyUsage = serverAuth\n' "${KUBEHENGE_E2E_OIDC_ADDRESS:?}" > "${mirror}/san.cnf"
        openssl x509 -req -in "${mirror}/tls.csr" -CA "${mirror}/ca.crt" -CAkey "${mirror}/ca.key" -CAcreateserial \
            -CAserial "${mirror}/ca.srl" -days 2 -extfile "${mirror}/san.cnf" -out "${mirror}/tls.crt" 2> /dev/null
    fi
    started=$(date +%s)
    sh "${repo}/test/e2e/ci/releases.sh" fetch "${work}/releases" "${releases_lane}"
    finished=$(date +%s)
    echo "the releases the guests install are in place in $((finished - started)) s (${releases_key})"
    mirror_url="https://${KUBEHENGE_E2E_OIDC_ADDRESS}:8944"
    if ! curl -fsS --cacert "${mirror}/ca.crt" -o /dev/null "${mirror_url}/" 2> /dev/null; then
        python3 -c '
import http.server, ssl, sys, functools
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=sys.argv[1])
s = http.server.ThreadingHTTPServer(("0.0.0.0", int(sys.argv[2])), handler)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(sys.argv[3], sys.argv[4])
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()' "${work}/releases" 8944 "${mirror}/tls.crt" "${mirror}/tls.key" >> "${work}/mirror.log" 2>&1 &
        waited=0
        until curl -fsS --cacert "${mirror}/ca.crt" -o /dev/null "${mirror_url}/" 2> /dev/null; do
            if [ "${waited}" -ge 30 ]; then
                cat "${work}/mirror.log" >&2
                echo "the release mirror did not answer in 30 s" >&2
                exit 1
            fi
            sleep 1
            waited=$((waited + 1))
        done
    fi
    case ",${releases_lane}," in
        *,k3s-addons-b,* | *,k3s-addons-b+*)
            KUBEHENGE_E2E_RELEASE_MIRROR=$(jq -cn --arg u "${mirror_url}" --rawfile ca "${mirror}/ca.crt" '{url: $u, caBundle: $ca}')
            export KUBEHENGE_E2E_RELEASE_MIRROR
            ;;
        *)
            TF_VAR_release_mirror=$(jq -cn --arg u "${mirror_url}" --rawfile ca "${mirror}/ca.crt" '{url: $u, ca_bundle: $ca}')
            export TF_VAR_release_mirror
            ;;
    esac
fi

case "${test}" in
    rke2 | rke2-machines | k3s | k3s-machines | kubeadm | talos)
        # shellcheck source=../providers-behind.sh
        . "${repo}/test/e2e/providers-behind.sh"
        echo "== the management cluster applied with the providers held back: ${behind_names_lane}"
        behind_lane
        KUBEHENGE_E2E_MANAGEMENT_DIR="${work}/mgmt"
        export KUBEHENGE_E2E_MANAGEMENT_DIR
        ;;
    *) ;;
esac

tofu -chdir="${work}/mgmt" init -input=false -lockfile=readonly > /dev/null
# Proxmox VE can fail to start a download's task when another of its tasks ends at that moment.
attempt=1
while ! tofu -chdir="${work}/mgmt" apply -input=false -auto-approve -no-color > "${work}/apply.log" 2>&1; do
    errors=$(grep -c '^Error: ' "${work}/apply.log" || true)
    raced=$(grep -c '^Error: Error downloading file from url' "${work}/apply.log" || true)
    unstarted=$(grep -c 'got no worker upid' "${work}/apply.log" || true)
    if [ "${attempt}" -lt 3 ] && [ "${errors}" -gt 0 ] && [ "${raced}" = "${errors}" ] && [ "${unstarted}" = "${errors}" ]; then
        mv "${work}/apply.log" "${work}/apply-${attempt}.log"
        attempt=$((attempt + 1))
        echo "Proxmox VE did not start a download's task. Running the apply again in 30 s, attempt ${attempt} of 3" >&2
        sleep 30
        continue
    fi
    tail -n 50 "${work}/apply.log" >&2
    (umask 077 && tofu -chdir="${work}/mgmt" output -raw kubeconfig > "${work}/kubeconfig.yaml") ||
        rm -f "${work}/kubeconfig.yaml"
    exit 1
done
(umask 077 && tofu -chdir="${work}/mgmt" output -raw kubeconfig > "${work}/kubeconfig.yaml")
export KUBECONFIG="${work}/kubeconfig.yaml"
(umask 077 && tofu -chdir="${work}/mgmt" output -raw talosconfig > "${work}/mgmt/talosconfig")

templates_made
kubectl wait --for=condition=Discovered extensionconfig/kubehenge --timeout=5m

export KUBEHENGE_E2E_CONTROL_PLANE_CORES=4
case "${test}" in
    *-addons-?) export KUBEHENGE_E2E_PART="addons-${test##*-}" ;;
    *-etcd | *-machines) export KUBEHENGE_E2E_PART="${test#*-}" ;;
    rke2 | k3s | kubeadm | talos) export KUBEHENGE_E2E_PART=lifecycle ;;
    *) ;;
esac
case "${test}" in
    k3s | k3s-* | kubeadm-addons-b | rke2-addons-c | talos-addons-b) export KUBEHENGE_E2E_NAMESPACE=e2e-team ;;
    *) ;;
esac
case "${test}" in
    rke2 | rke2-*)
        export KUBEHENGE_E2E_LOAD_BALANCER=kube-vip
        case "${test}" in
            rke2 | rke2-etcd) export KUBEHENGE_E2E_HA_GROUPS=1 ;;
            *) ;;
        esac
        e2e e2e-workload-cluster CLASS=kubehenge-rke2 VERSION="${rke2_from}" UPGRADE="${rke2_to}"
        ;;
    k3s | k3s-*)
        case "${test}" in
            k3s | k3s-etcd | k3s-machines) export KUBEHENGE_E2E_STORAGE=own ;;
            *) ;;
        esac
        case "${test}" in
            k3s | k3s-etcd)
                export KUBEHENGE_E2E_LOCAL_STORAGE=local KUBEHENGE_E2E_VOLUME_SNAPSHOTS=1
                ;;
            *) ;;
        esac
        e2e e2e-workload-cluster CLASS=kubehenge-k3s VERSION="${k3s_from}" UPGRADE="${k3s_to}"
        case "${built}:${test}" in
            true:k3s | true:k3s-machines)
                kept=$(kubectl -n kubehenge-system get configmap kubehenge-release-pins -o jsonpath='{.data.pins}')
                case "${kept}" in
                    *"${k3s_to} "*) ;;
                    *)
                        echo "the checksums of k3s ${k3s_to}, which this build does not ship, were not kept" >&2
                        exit 1
                        ;;
                esac
                ;;
            *) ;;
        esac
        ;;
    kubeadm | kubeadm-addons-?)
        export KUBEHENGE_E2E_CNI="${KUBEHENGE_E2E_CNI:-cilium}"
        if [ "${test}" = kubeadm ]; then
            export KUBEHENGE_E2E_UNSEEN_BRIDGE=vmbr99
            ntp_rule='FORWARD -i vmbr0 -p udp --dport 123 -j DROP'
            export KUBEHENGE_E2E_NTP_BLOCK="docker exec kubehenge-e2e-pve iptables-nft -I ${ntp_rule}"
            export KUBEHENGE_E2E_NTP_UNBLOCK="docker exec kubehenge-e2e-pve iptables-nft -D ${ntp_rule}"
        fi
        e2e e2e-workload-cluster CLASS=kubehenge-kubeadm VERSION="${from}" UPGRADE="${to}"
        ;;
    talos | talos-addons-?)
        export KUBEHENGE_E2E_TALOS_VERSION="${talos_from}" KUBEHENGE_E2E_TALOS_UPGRADE="${talos_to}"
        e2e e2e-workload-cluster CLASS=kubehenge-talos VERSION="${from}" UPGRADE="${to}"
        ;;
    rancher)
        export KUBEHENGE_E2E_RANCHER_ENDPOINT=172.20.99.20 KUBEHENGE_E2E_RANCHER_ADDRESSES=172.20.99.21-172.20.99.24
        export KUBEHENGE_E2E_DOWNSTREAM_ENDPOINT=172.20.99.25 KUBEHENGE_E2E_DOWNSTREAM_ADDRESSES=172.20.99.26-172.20.99.29
        export KUBEHENGE_E2E_RANCHER_VERSION="${k3s_from}" KUBEHENGE_E2E_DOWNSTREAM_VERSION="${k3s_from}"
        export KUBEHENGE_E2E_BLOCKED_VERSION="${k3s_to}"
        e2e e2e-rancher
        ;;
    cluster-mesh)
        export KUBEHENGE_E2E_EAST_ENDPOINT=172.20.99.20 KUBEHENGE_E2E_EAST_ADDRESSES=172.20.99.21-172.20.99.24
        export KUBEHENGE_E2E_WEST_ENDPOINT=172.20.99.25 KUBEHENGE_E2E_WEST_ADDRESSES=172.20.99.26-172.20.99.29
        export KUBEHENGE_E2E_VERSION="${k3s_from}"
        e2e e2e-cluster-mesh
        ;;
    node-image-refresh)
        export KUBEHENGE_E2E_VERSION="${k3s_from}"
        e2e e2e-node-image-refresh
        ;;
    autoscaler)
        export KUBEHENGE_E2E_ENDPOINT=172.20.99.20 KUBEHENGE_E2E_ADDRESSES=172.20.99.21-172.20.99.24
        export KUBEHENGE_E2E_VERSION="${k3s_from}"
        e2e e2e-autoscaler
        ;;
    control-plane-ha)
        export KUBEHENGE_E2E_VERSION="${from}+k3s1"
        e2e e2e-control-plane-ha
        ;;
    change-mix)
        export KUBEHENGE_E2E_NAMESPACE=e2e-team
        case "${mix_distribution}" in
            rke2) export KUBEHENGE_E2E_VERSION="${rke2_from}" ;;
            k3s) export KUBEHENGE_E2E_VERSION="${k3s_from}" ;;
            kubeadm) export KUBEHENGE_E2E_VERSION="${from}" ;;
            *) export KUBEHENGE_E2E_VERSION="${from}" KUBEHENGE_E2E_TALOS_VERSION="${talos_from}" ;;
        esac
        e2e e2e-change-mix
        ;;
    two-nodes)
        export KUBEHENGE_E2E_VERSION="${from}+k3s1"
        export KUBEHENGE_E2E_DOWN='docker exec kubehenge-e2e-pve2 systemctl stop pve-ha-lrm pve-ha-crm pvestatd pveproxy pvedaemon pve-cluster corosync && docker exec kubehenge-e2e-pve pvecm expected 1'
        export KUBEHENGE_E2E_UP='docker exec kubehenge-e2e-pve2 systemctl start corosync pve-cluster pvedaemon pveproxy pvestatd'
        export KUBEHENGE_E2E_API_DOWN='docker exec kubehenge-e2e-pve iptables-nft -I INPUT -p tcp --dport 8006 ! -s 172.21.99.4 ! -i lo -j DROP'
        export KUBEHENGE_E2E_API_UP='docker exec kubehenge-e2e-pve iptables-nft -D INPUT -p tcp --dport 8006 ! -s 172.21.99.4 ! -i lo -j DROP'
        docker exec kubehenge-e2e-pve sh -c 'mkdir -p /etc/pve/ha && echo "{\"node_status\":{\"pve\":\"online\",\"pve2\":\"online\"}}" >/etc/pve/ha/manager_status'
        e2e e2e-two-nodes
        ;;
    *) ;;
esac

if [ -n "${egress}" ]; then
    sh "${repo}/test/e2e/ci/egress.sh" check "${work}" "${egress}" '172\.20\.99\.1[1-3]' '172\.20\.99\.2[1-9]'
fi
