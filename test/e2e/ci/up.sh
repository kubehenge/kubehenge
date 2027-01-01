#!/bin/sh
set -eu

work=${1:?usage: $0 <work directory>}
script=$(readlink -f "$0")
here=$(dirname "${script}")
# renovate: datasource=docker depName=registry
REGISTRY_IMAGE=registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a

mkdir -p "${work}/vz"
work=$(readlink -f "${work}")
if [ "${KUBEHENGE_E2E_PVE_BUILT:-}" != 1 ]; then
    if [ -z "${KUBEHENGE_E2E_PVE_VERSION:-}" ]; then
        found=$("${here}/../../../scripts/pve-version.sh")
        KUBEHENGE_E2E_PVE_VERSION=${found#version=}
    fi
    # docker build -q leaves out why apt-get failed, so the whole output goes to a log.
    base=$(sed -n 's/^ARG BASE_IMAGE=//p' "${here}/../pve/Dockerfile")
    for try in 1 2 3; do
        [ "${try}" -lt 3 ] || base=mirror.gcr.io/library/debian@${base#*@}
        docker build --progress=plain --build-arg PVE_VERSION="${KUBEHENGE_E2E_PVE_VERSION}" --build-arg BASE_IMAGE="${base}" -t kubehenge-e2e-pve "${here}/../pve" > "${work}/pve-build.log" 2>&1 && break
        tail -n 80 "${work}/pve-build.log" >&2
        [ "${try}" -lt 3 ] || exit 1
        echo "building Proxmox VE's image failed (try ${try} of 3), trying again in 60 s" >&2
        sleep 60
    done
fi
if [ "${KUBEHENGE_E2E_IPV6:-}" = 1 ]; then
    docker network create --ipv6 --subnet 172.21.99.0/24 --gateway 172.21.99.1 \
        --subnet fd99:21:99::/64 kubehenge-e2e > /dev/null
    # Proxmox VE's API certificate names only the first address its host name resolves to, and
    # glibc sorts the IPv6 one first.
    printf 'precedence %s\n' '::1/128 50' '::/0 40' '2002::/16 30' '::/96 20' '::ffff:0:0/96 100' > "${work}/gai.conf"
    set -- --ip6 fd99:21:99::2 -v "${work}/gai.conf:/etc/gai.conf:ro"
else
    set --
    docker network create --subnet 172.21.99.0/24 --gateway 172.21.99.1 kubehenge-e2e > /dev/null
fi
if [ -n "${KUBEHENGE_E2E_PVE_MEMORY_MIB:-}" ]; then
    sh "${here}/lxcfs.sh" "${work}"
    set -- "$@" --memory "${KUBEHENGE_E2E_PVE_MEMORY_MIB}m" -v "${work}/lxcfs/proc/meminfo:/proc/meminfo"
fi
# AppArmor kernels need securityfs, which Docker does not mount, for LXC to start a container.
# corosync fills Docker's 64 MiB /dev/shm in a cluster of two.
docker run -d --name kubehenge-e2e-pve --hostname pve --privileged --cgroupns=private \
    --network kubehenge-e2e --ip 172.21.99.2 "$@" --tmpfs /run --tmpfs /run/lock --shm-size 1g \
    -v /sys/kernel/security:/sys/kernel/security -v "${work}/vz:/var/lib/vz" kubehenge-e2e-pve > /dev/null
mkdir -p "${work}/build/registry"
# shellcheck source=test/e2e/ci/pull-registry.sh
. "${here}/pull-registry.sh"
pull_registry_image
docker run -d --name kubehenge-e2e-registry --network kubehenge-e2e --ip 172.21.99.3 \
    -v "${work}/build/registry:/var/lib/registry" -e OTEL_TRACES_EXPORTER=none "${REGISTRY_IMAGE}" > /dev/null

pve() { docker exec kubehenge-e2e-pve "$@"; }
deadline=$(($(date +%s) + 600))
# pvesh answers once the configuration file system is up; the API's certificate is written when
# pveproxy starts, after it.
# shellcheck disable=SC2310 # pve wraps one docker exec, whose status is what the loop polls and reports.
until pve systemctl is-active --quiet pveproxy.service && pve pvesh get /version > /dev/null 2>&1; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "Proxmox VE did not start within 10 minutes" >&2
        pve systemctl --failed --no-pager >&2 || true
        pve journalctl -b --no-pager -n 200 >&2 || true
        exit 1
    fi
    sleep 3
done
pve pveversion
# The kernel refuses an unprivileged container a /proc of its own ("Mount too revealing") unless
# this node has one with nothing mounted over any part of it.
[ -z "${KUBEHENGE_E2E_PVE_MEMORY_MIB:-}" ] || pve mount --mkdir -t proc proc /run/whole-proc
# pve-firewall applies no rule on runner kernels, and a running guest moves to nftables only on restart.
pve pvesh set /nodes/pve/firewall/options --nftables 1 --enable 0
# Proxmox VE copies a volume over SSH to its own node too, checking the host key pvecm updatecerts wrote.
known=/etc/pve/nodes/pve/ssh_known_hosts
# shellcheck disable=SC2310 # pve wraps one docker exec, whose status is what the loop polls and reports.
until ssh_error=$(pve ssh -e none -o UserKnownHostsFile="${known}" -o GlobalKnownHostsFile=none \
    -o BatchMode=yes -o HostKeyAlias=pve root@172.21.99.2 true 2>&1); do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "Proxmox VE does not reach itself over SSH: ${ssh_error}" >&2
        pve systemctl status --no-pager ssh-host-keys.service ssh.service >&2 || true
        exit 1
    fi
    sleep 3
done
pve pvesm set local --content iso,vztmpl,backup,images,snippets,import,rootdir
pve pvesm add dir own --path /var/lib/vz/own --mkdir 1 --content images
pve cat /etc/pve/pve-root-ca.pem > "${work}/pve-root-ca.pem"
secret=$(pve pveum user token add root@pam e2e --privsep 0 --output-format json |
    sed -n 's/.*"value" *: *"\([^"]*\)".*/\1/p')
[ -n "${secret}" ]
sudo ip route replace 172.20.99.0/24 via 172.21.99.2
grep -qx '172.21.99.2 pve' /etc/hosts || echo '172.21.99.2 pve' | sudo tee -a /etc/hosts > /dev/null
if [ "${KUBEHENGE_E2E_IPV6:-}" = 1 ]; then
    sudo ip -6 route replace fd99:20:99::/64 via fd99:21:99::2
fi

umask 077
cat > "${work}/env" << EOF
export KUBEHENGE_PROXMOX_URL=https://pve:8006
export KUBEHENGE_PROXMOX_TOKEN='root@pam!e2e=${secret}'
export KUBEHENGE_PROXMOX_CA=${work}/pve-root-ca.pem
export KUBEHENGE_E2E_NODE=pve KUBEHENGE_E2E_STORAGE=local KUBEHENGE_E2E_BRIDGE=vmbr0
export KUBEHENGE_E2E_PREFIX=24 KUBEHENGE_E2E_GATEWAY=172.20.99.1 KUBEHENGE_E2E_DNS=172.20.99.1
export KUBEHENGE_E2E_ENDPOINT=172.20.99.20 KUBEHENGE_E2E_ADDRESSES=172.20.99.21-172.20.99.29
export KUBEHENGE_E2E_LOAD_BALANCER_ADDRESSES=172.20.99.30-172.20.99.39
export KUBEHENGE_E2E_IPV6_PREFIX=64 KUBEHENGE_E2E_IPV6_GATEWAY=fd99:20:99::1 KUBEHENGE_E2E_IPV6_DNS=fd99:20:99::1
export KUBEHENGE_E2E_IPV6_ENDPOINT=fd99:20:99::20 KUBEHENGE_E2E_IPV6_ADDRESSES=fd99:20:99::21-fd99:20:99::29
export KUBEHENGE_E2E_IPV6_LOAD_BALANCER_ADDRESSES=fd99:20:99::30-fd99:20:99::39
export KUBEHENGE_E2E_OIDC_ADDRESS=172.21.99.1
export KUBEHENGE_E2E_REGISTRY=172.21.99.3:5000
EOF
echo "Proxmox VE is up at https://pve:8006 (172.21.99.2); settings in ${work}/env"
