#!/bin/sh
# shellcheck disable=SC2024 # the logs are this user's files, only the program runs as root
set -eu

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
bundle_init "${1:?usage: $0 <work directory>}"

mirror=127.0.0.1:5999
log=${dir}/names.log
socket=${dir}/containerd/containerd.sock
containerd_pid=
cleanup() {
    [ -z "${containerd_pid}" ] || sudo kill "${containerd_pid}" 2> /dev/null || true
    stop_servers
}
trap cleanup EXIT

pinned https://github.com/containerd/containerd/releases/download/v2.4.4/containerd-2.4.4-linux-amd64.tar.gz \
    303459653ef8ca12ed05e636a7c0e320e5b801d71db10f66cb65e01add55c39b "${dir}/containerd.tar.gz"
tar -xzf "${dir}/containerd.tar.gz" -C "${dir}"
pinned https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-64bit.tar.gz \
    c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6 "${dir}/trivy.tar.gz"
tar -xzf "${dir}/trivy.tar.gz" -C "${dir}/bin" trivy
refuser "${mirror%:*}" "${mirror#*:}" 404 "${log}"

mkdir -p "${dir}/containerd" "${dir}/hosts/_default"
cat > "${dir}/containerd/config.toml" << EOF
version = 3
root = "${dir}/containerd/root"
state = "${dir}/containerd/state"
[grpc]
  address = "${socket}"
EOF
cat > "${dir}/hosts/_default/hosts.toml" << EOF
[host."http://${mirror}"]
  capabilities = ["pull", "resolve"]
EOF
sudo "${dir}/bin/containerd" --config "${dir}/containerd/config.toml" > "${dir}/containerd.log" 2>&1 &
containerd_pid=$!
waited=0
until sudo "${dir}/bin/ctr" -a "${socket}" version > /dev/null 2>&1; do
    waited=$((waited + 1))
    [ "${waited}" -lt 60 ] || could_not_run "containerd did not start: $(tail -n 3 "${dir}/containerd.log")"
    sleep 1
done

: > "${log}"
for image in registry.k8s.io/pause:3.10.2 ghcr.io/siderolabs/flannel:v0.28.11; do
    sudo timeout 120 "${dir}/bin/ctr" -a "${socket}" images pull --hosts-dir "${dir}/hosts" \
        --platform linux/amd64 "${image}" > "${dir}/ctr.log" 2>&1 || true
done
said=$(asked "${log}")
verdict=fails
if grep -q 'ns=registry.k8s.io' "${log}" && grep -q 'ns=ghcr.io' "${log}"; then verdict=holds; fi
proof 4.1 "containerd 2.4.4 sends a * mirror the registry as ns" "${verdict}" "${said:-nothing: $(tail -n 3 "${dir}/ctr.log")}"

# Helm and Trivy hold when the mirror was asked for the bare name, with no ns.
bare() {
    said=$(asked "${log}")
    verdict=fails
    if grep -q " /v2/$3" "${log}" && ! grep -q '[?&]ns=' "${log}"; then verdict=holds; fi
    proof "$1" "$2" "${verdict}" "${said:-nothing: $(tail -n 3 "${dir}/tool.log")}"
}

: > "${log}"
timeout 120 helm pull "oci://${mirror}/projectcalico/charts/tigera-operator" --version v3.31.0 --plain-http \
    --destination "${dir}" > "${dir}/tool.log" 2>&1 || true
bare 4.2 "Helm sends a mirror the bare repository name and no ns for an OCI chart" projectcalico/

: > "${log}"
timeout 120 "${dir}/bin/trivy" image --download-db-only --db-repository "${mirror}/aquasecurity/trivy-db:2" \
    --insecure --cache-dir "${dir}/trivy-cache" > "${dir}/tool.log" 2>&1 || true
bare 4.3 "Trivy 0.77.0 asks a mirror for its list by the bare name and no ns" aquasecurity/
