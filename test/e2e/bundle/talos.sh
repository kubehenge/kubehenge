#!/bin/sh
# shellcheck disable=SC2310 # the helpers end with could_not_run or report through proof, never through set -e
set -eu

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
bundle_init "${1:?usage: $0 <work directory>}"

node=172.20.99.20
runner=172.21.99.1
mirror=172.21.99.5:5000
vmid=9100
registry_name=kubehenge-e2e-bundle-registry
installer=factory.talos.dev/nocloud-installer/ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515
dns_pid=${dir}/dnsmasq.pid
dns_log=${dir}/dns.log

names_status=0
sh "${bundle}/names.sh" "${work}" || names_status=$?

# shellcheck disable=SC2329 # run by the EXIT trap
cleanup() {
    sh "${repo}/test/e2e/ci/egress.sh" stop "${work}" || true
    stop_servers
    [ ! -s "${dns_pid}" ] || sudo kill "$(cat "${dns_pid}")" 2> /dev/null || true
    docker rm -f "${registry_name}" > /dev/null 2>&1 || true
}
trap cleanup EXIT

pinned https://github.com/google/go-containerregistry/releases/download/v0.22.1/go-containerregistry_Linux_x86_64.tar.gz \
    0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0 "${dir}/crane.tar.gz"
tar -xzf "${dir}/crane.tar.gz" -C "${dir}/bin" crane

# renovate: datasource=docker depName=registry
REGISTRY_IMAGE=registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a
# shellcheck source=../ci/pull-registry.sh
. "${repo}/test/e2e/ci/pull-registry.sh"
pull_registry_image
registry() {
    docker rm -f "${registry_name}" > /dev/null 2>&1 || true
    docker run -d --name "${registry_name}" --network kubehenge-e2e --ip "${mirror%:*}" \
        -v "${dir}/registry:/var/lib/registry" -e OTEL_TRACES_EXPORTER=none "$@" "${REGISTRY_IMAGE}" > /dev/null
    answers "${mirror%:*}" "${mirror#*:}"
}

mkdir -p "${dir}/registry"
registry
signatures=0
while read -r line; do
    reference=${line%@*}
    digest=${line#*@}
    repository=${reference%:*}
    path=${repository#*/}
    "${dir}/bin/crane" copy --insecure "${repository}@${digest}" "${mirror}/${path}:${reference##*:}" \
        > "${dir}/crane.log" 2>&1 < /dev/null || could_not_run "copying ${reference}: $(tail -n 3 "${dir}/crane.log")"
    for tag in "sha256-${digest#sha256:}.sig" "sha256-${digest#sha256:}"; do
        if "${dir}/bin/crane" copy --insecure "${repository}:${tag}" "${mirror}/${path}:${tag}" \
            > "${dir}/crane.log" 2>&1 < /dev/null; then
            signatures=$((signatures + 1))
        fi
    done
done < "${bundle}/images.txt"
echo "the mirror holds the images and ${signatures} signature tags"
registry -e 'REGISTRY_STORAGE_MAINTENANCE_READONLY={enabled: true}'
refused=$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://${mirror}/v2/probe/blobs/uploads/")
[ "${refused}" = 405 ] || could_not_run "the registry is not read-only: an upload answered ${refused}"

mkdir -p "${dir}/files"
cat > "${dir}/files/extra.yaml" << 'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: from-file-server
  namespace: default
EOF
fileserver "${runner}" 8090 "${dir}/files" "${dir}/files.log"

command -v dnsmasq > /dev/null || sudo apt-get install -y -qq dnsmasq-base > /dev/null ||
    could_not_run "installing dnsmasq"
: > "${dns_log}"
chmod 666 "${dns_log}"
sudo dnsmasq --listen-address="${runner}" --bind-interfaces --no-resolv --no-hosts --log-queries \
    --log-facility="${dns_log}" --pid-file="${dns_pid}" --user=root || could_not_run "starting dnsmasq"

sh "${repo}/test/e2e/ci/egress.sh" start "${work}" isolated || could_not_run "cutting the guests off"

pinned "https://factory.talos.dev/image/${installer##*/}/v1.14.8/nocloud-amd64.qcow2" \
    ed7fb6415e81b115fb9ab64685da27baf06aaec24ddf50bd9ad76affd8281992 "${dir}/talos.qcow2"
pve mkdir -p /var/lib/vz/import
docker cp "${dir}/talos.qcow2" kubehenge-e2e-pve:/var/lib/vz/import/bundle-talos.qcow2
rm "${dir}/talos.qcow2"

cat > "${dir}/delete.yaml" << 'EOF'
apiVersion: v1alpha1
kind: DiscoveryServiceConfig
name: default
$patch: delete
EOF
cat > "${dir}/isolated.yaml" << EOF
apiVersion: v1alpha1
kind: RegistryMirrorConfig
name: "*"
endpoints:
  - url: http://${mirror}
---
apiVersion: v1alpha1
kind: ResolverConfig
nameservers:
  - address: ${runner}
---
apiVersion: v1alpha1
kind: TimeSyncConfig
ntp:
  servers:
    - ${runner}
---
apiVersion: v1alpha1
kind: KubeExternalManifestConfig
name: from-file-server
url: http://${runner}:8090/extra.yaml
EOF
# The rules of management-cluster/talos.tf.
cat > "${dir}/rules.yaml" << 'EOF'
apiVersion: v1alpha1
kind: ImageVerificationConfig
rules:
  - image: factory.talos.dev/*
    keyless:
      issuer: https://accounts.google.com
      subject: image-factory-signing@talos-production.iam.gserviceaccount.com
  - image: ghcr.io/siderolabs/*
    keyless:
      issuer: https://accounts.google.com
      subjectRegex: '^(releasemgr-svc@talos-production\.iam\.gserviceaccount\.com|[^@]+@siderolabs\.com)$'
  - image: registry.k8s.io/*
    keyless:
      issuer: https://accounts.google.com
      subjectRegex: '^(krel-trust|promoter-summaries)@k8s-releng-prod\.iam\.gserviceaccount\.com$'
EOF

conf=${dir}/talos
t() { timeout 1200 talosctl --talosconfig "${conf}/talosconfig" -e "${node}" -n "${node}" "$@"; }
k() { kubectl --kubeconfig "${conf}/kubeconfig" --request-timeout=20s "$@"; }

within() {
    within_end=$(($(date +%s) + $1))
    shift
    until "$@" > "${dir}/within.log" 2>&1; do
        [ "$(date +%s)" -lt "${within_end}" ] || return 1
        sleep 5
    done
}

make_node() {
    pve qm stop "${vmid}" > /dev/null 2>&1 || true
    pve qm destroy "${vmid}" --purge > /dev/null 2>&1 || true
    pve qm create "${vmid}" --name bundle-talos --memory 4096 --cores 2 --cpu host --ostype l26 \
        --net0 virtio,bridge=vmbr0 --scsihw virtio-scsi-single \
        --scsi0 local:0,import-from=local:import/bundle-talos.qcow2,format=qcow2 --ide2 local:cloudinit \
        --ipconfig0 "ip=${node}/24,gw=172.20.99.1" --nameserver "${runner}" --serial0 socket > /dev/null ||
        could_not_run "creating the Talos VM"
    pve qm disk resize "${vmid}" scsi0 20G > /dev/null || could_not_run "growing the Talos VM's disk"
    pve qm start "${vmid}" || could_not_run "starting the Talos VM"
    within 300 talosctl -n "${node}" -e "${node}" get disks --insecure ||
        could_not_run "Talos did not reach maintenance mode: $(tail -n 3 "${dir}/within.log")"
}

configure() {
    rm -rf "${conf}"
    talosctl gen config bundle "https://${node}:6443" --output "${conf}" \
        --output-types controlplane,talosconfig --talos-version v1.14 --kubernetes-version 1.36.5 \
        --install-image "${installer}:v1.14.8" --install-disk /dev/sda \
        --config-patch "@${dir}/delete.yaml" --config-patch "@${dir}/isolated.yaml" "$@" ||
        could_not_run "writing the machine configuration"
    talosctl apply-config --insecure -n "${node}" -e "${node}" -f "${conf}/controlplane.yaml" ||
        could_not_run "applying the machine configuration"
    within 600 t version || could_not_run "the Talos API did not come back: $(tail -n 3 "${dir}/within.log")"
}

names() {
    sed -n 's/.* query\[[A-Z0-9]*\] \([^ ]*\) from .*/\1/p' "${dns_log}" | sort -u | tr '\n' ' '
}

missed() {
    docker logs "${registry_name}" 2>&1 | sed -n 's/.*"\(GET\|HEAD\) \(\/v2\/[^ ]*\) HTTP[^"]*" 404 .*/\2/p' |
        sort -u | head -n 8 | tr '\n' ' '
}

trouble() {
    said=$(t dmesg 2> /dev/null | grep -iE 'error|fail|verif' | tail -n 4 | cut -c1-220 | tr '\n' ' ' || true)
    echo "not in the mirror: $(missed); dmesg: ${said}"
}

make_node
configure --config-patch "@${dir}/rules.yaml"
within 600 t image list || could_not_run "the node's container runtime did not come up"
verdict=fails
said=
for image in registry.k8s.io/pause:3.10.2 ghcr.io/siderolabs/flannel:v0.28.11 "${installer}:v1.14.8"; do
    if answer=$(t image pull "${image}" 2>&1); then
        said="${said} [${image} was pulled]"
    else
        if printf '%s' "${answer}" | grep -qiE 'verif|signature|sigstore|keyless|tuf'; then verdict=holds; fi
        said="${said} [${image}: $(printf '%s' "${answer}" | tail -n 2 | cut -c1-240)]"
    fi
done
said="${said} $(t dmesg 2> /dev/null | grep -iE 'verif|signature|sigstore' | tail -n 2 | cut -c1-220 | tr '\n' ' ' || true)"
proof 1.1 "today's keyless rules refuse pulls from the mirror without internet" "${verdict}" "${said}"
echo "with the rules, the node asked for: $(names)" | tee -a "${out}"

: > "${dns_log}"
make_node
configure
installed=false
if within 600 t bootstrap && within 300 t kubeconfig "${conf}/kubeconfig" --force &&
    within 900 k wait --for=condition=Ready node --all --timeout=10s &&
    within 600 k -n kube-system rollout status deployment/coredns --timeout=10s; then
    installed=true
    proof 1.2 "without the keyless rules Talos installs from one * mirror with no internet" holds \
        "$(k get nodes -o wide --no-headers | tr -s ' ')"
else
    proof 1.2 "without the keyless rules Talos installs from one * mirror with no internet" fails \
        "$(tail -n 2 "${dir}/within.log") $(trouble)"
fi

if within 180 k get configmap -n default from-file-server; then
    proof 1.3 "the node takes a manifest from the plain file server" holds "$(grep extra.yaml "${dir}/files.log" | tail -n 1)"
else
    proof 1.3 "the node takes a manifest from the plain file server" fails \
        "the server saw: $(grep -c extra.yaml "${dir}/files.log" || true) requests"
fi

claim="Talos upgrades from v1.14.8 to v1.14.9 through the mirror"
if "${installed}" && t upgrade --image "${installer}:v1.14.9" --wait --timeout 15m > "${dir}/upgrade.log" 2>&1 &&
    within 600 sh -c 'talosctl --talosconfig "$0/talosconfig" -e "$1" -n "$1" version --short | sed -n "/Server/,\$p" | grep -q v1.14.9' \
        "${conf}" "${node}"; then
    proof 1.4 "${claim}" holds "the server answers v1.14.9"
else
    proof 1.4 "${claim}" fails "installed=${installed} $(tail -n 3 "${dir}/upgrade.log" 2> /dev/null || true) $(trouble)"
fi

claim="Kubernetes upgrades from v1.36.5 to v1.37.4 through the mirror"
if "${installed}" && within 600 k wait --for=condition=Ready node --all --timeout=10s &&
    t upgrade-k8s --to 1.37.4 > "${dir}/upgrade-k8s.log" 2>&1 &&
    within 600 sh -c 'kubectl --kubeconfig "$0" get nodes -o jsonpath="{..kubeletVersion}" | grep -qx v1.37.4' \
        "${conf}/kubeconfig"; then
    proof 1.5 "${claim}" holds "the node's kubelet is v1.37.4"
else
    proof 1.5 "${claim}" fails "installed=${installed} $(tail -n 3 "${dir}/upgrade-k8s.log" 2> /dev/null || true) $(trouble)"
fi

asked_names=$(names)
around=$(sudo nft list set ip kubehenge_e2e_egress around | tr -s ' \n\t' ' ')
verdict=fails
[ -n "${asked_names}" ] || verdict=holds
proof 1.6 "the node asks for no outside name" "${verdict}" "names: ${asked_names:-none}; outside addresses tried: ${around}"

exit "${names_status}"
