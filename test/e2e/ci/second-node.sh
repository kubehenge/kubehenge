#!/bin/sh
set -eu

work=$(readlink -f "${1:?usage: $0 <work directory>}")
# shellcheck source=/dev/null
. "${work}/env"
: "${KUBEHENGE_PROXMOX_URL:?}" "${KUBEHENGE_PROXMOX_TOKEN:?}" "${KUBEHENGE_PROXMOX_CA:?}"

on() {
    node=$1
    shift
    docker exec "kubehenge-e2e-${node}" "$@"
}

pve2_mib=6656

sh "$(dirname "$0")/lxcfs.sh" "${work}"

mkdir -p "${work}/vz/shared" "${work}/vz2"
docker run -d --name kubehenge-e2e-pve2 --hostname pve2 --privileged --cgroupns=private \
    --network kubehenge-e2e --ip 172.21.99.4 --tmpfs /run --tmpfs /run/lock --shm-size 1g \
    --memory "${pve2_mib}m" -v "${work}/lxcfs/proc/meminfo:/proc/meminfo" \
    -v /sys/kernel/security:/sys/kernel/security -v "${work}/vz2:/var/lib/vz" \
    -v "${work}/vz/shared:/var/lib/vz/shared" kubehenge-e2e-pve > /dev/null
total=$(on pve2 cat /proc/meminfo | awk '/^MemTotal:/ { print int($2 / 1024) }')
[ "${total}" = "${pve2_mib}" ] || {
    echo "pve2 reports ${total} MiB of memory, not the ${pve2_mib} MiB of its own" >&2
    exit 1
}

deadline=$(($(date +%s) + 600))
# shellcheck disable=SC2310 # on wraps one docker exec, whose status is what the loop polls and reports.
until on pve2 systemctl is-active --quiet pveproxy.service && on pve2 pvesh get /version > /dev/null 2>&1; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "Proxmox VE did not start on pve2 within 10 minutes" >&2
        on pve2 systemctl --failed --no-pager >&2 || true
        exit 1
    fi
    sleep 3
done

# Proxmox VE names its nodes by host name, which Docker's /etc/hosts knows only for the container
# itself.
on pve sh -c 'echo "172.21.99.4 pve2" >> /etc/hosts'
on pve2 sh -c 'echo "172.21.99.2 pve" >> /etc/hosts'

docker network create --subnet 172.22.99.0/24 kubehenge-e2e-vms > /dev/null
for node in pve pve2; do
    docker network connect kubehenge-e2e-vms "kubehenge-e2e-${node}"
    port=$(on "${node}" ip -o -4 addr show | awk '$4 ~ /^172\.22\.99\./ { print $2; exit }')
    [ -n "${port}" ] || {
        echo "no port of the VMs' segment on ${node}" >&2
        exit 1
    }
    on "${node}" sh -c "ip addr flush dev ${port} && ip link set ${port} master vmbr0 up"
done
on pve2 sh -c 'ip addr del 172.20.99.1/24 dev vmbr0 && ip link set vmbr0 address 02:00:ac:14:63:02 &&
    systemctl stop dnsmasq.service &&
    iptables-nft -t nat -D POSTROUTING -s 172.20.99.0/24 -o eth0 -j MASQUERADE'

on pve pvecm create kubehenge-e2e --link0 172.21.99.2
# shellcheck disable=SC2310 # the file missing is the failure reported.
on pve test -f /etc/pve/corosync.conf || {
    echo "pve made no cluster" >&2
    on pve systemctl status --no-pager ssh.service ssh.socket >&2 || true
    on pve journalctl -u ssh.service -u ssh.socket --no-pager -n 50 >&2 || true
    on pve sshd -t >&2 || true
    exit 1
}
# A new cluster restarts corosync and refuses a join for seconds: "cluster not ready - no quorum?".
# shellcheck disable=SC2310 # polled; each check that fails is a cluster not quorate yet.
quorate() {
    on pve pvesh get /cluster/status --output-format json 2> /dev/null |
        jq -e 'any(.[]; .type == "cluster" and .quorate == 1)' > /dev/null
}
deadline=$(($(date +%s) + 120))
# shellcheck disable=SC2310 # quorate is what the loop polls and reports.
until quorate; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "pve's cluster was not quorate within 2 minutes of its creation" >&2
        on pve journalctl -u pve-cluster -u corosync --no-pager -n 100 >&2 || true
        exit 1
    fi
    sleep 2
done
fingerprint=$(on pve openssl x509 -in /etc/pve/nodes/pve/pve-ssl.pem -noout -fingerprint -sha256 | cut -d= -f2)
# Proxmox VE takes a join only with root@pam's password.
root_password=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
printf 'root:%s\n' "${root_password}" | docker exec -i kubehenge-e2e-pve chpasswd
on pve2 pvesh create /cluster/config/join --hostname 172.21.99.2 --fingerprint "${fingerprint}" \
    --password "${root_password}" --link0 172.21.99.4
# shellcheck disable=SC2310 # the file missing is the failure reported.
on pve2 test -f /etc/corosync/corosync.conf || {
    echo "pve2 did not join pve's cluster" >&2
    on pve journalctl -u pve-cluster -u corosync -u pveproxy -u pvedaemon --no-pager -n 100 >&2 || true
    exit 1
}
deadline=$(($(date +%s) + 120))
# shellcheck disable=SC2310 # polled; pve's certificate missing is pve2 not synced with pve yet.
until on pve2 test -f /etc/pve/nodes/pve/pve-ssl.pem; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "pve2's cluster file system did not sync with pve's within 2 minutes" >&2
        on pve2 journalctl -u pve-cluster --no-pager -n 100 >&2 || true
        exit 1
    fi
    sleep 2
done
# A resync of pve's cluster file system during the join can drop pve2's certificate and SSH keys.
# shellcheck disable=SC2310 # a file missing is the step to run again.
if ! on pve test -f /etc/pve/nodes/pve2/pve-ssl.pem || ! on pve test -f /etc/pve/nodes/pve2/ssh_known_hosts; then
    echo "the join's node files for pve2 were lost to a resync of pve's cluster file system; writing them again"
    on pve2 pvecm updatecerts --force
    on pve2 systemctl reload-or-restart pvedaemon pveproxy
fi
through_pve() {
    curl -sS --fail --max-time 20 --cacert "${KUBEHENGE_PROXMOX_CA}" \
        -H "Authorization: PVEAPIToken=${KUBEHENGE_PROXMOX_TOKEN}" \
        "${KUBEHENGE_PROXMOX_URL}/api2/json/nodes/pve2/status" > /dev/null
}
# shellcheck disable=SC2310 # polled; each check that fails is a cluster not there yet.
both_online() {
    on pve pvesh get /nodes --output-format json 2> /dev/null |
        jq -e '[.[] | select(.status == "online") | .node] | sort == ["pve", "pve2"]' > /dev/null &&
        on pve pvecm status 2> /dev/null | grep -q '^Quorate: *Yes' &&
        through_pve 2> /dev/null
}
deadline=$(($(date +%s) + 600))
# shellcheck disable=SC2310 # both_online is what the loop polls and reports.
until both_online; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "pve2 did not join pve's cluster within 10 minutes" >&2
        on pve pvecm status >&2 || true
        through_pve >&2 || true
        on pve journalctl -u pve-cluster -u corosync -u pveproxy --no-pager -n 100 >&2 || true
        on pve2 journalctl -u pve-cluster -u corosync -u pveproxy --no-pager -n 100 >&2 || true
        exit 1
    fi
    sleep 3
done
on pve2 pvesh set /nodes/pve2/firewall/options --nftables 1 --enable 0
on pve pvesm add dir shared --path /var/lib/vz/shared --shared 1 --content images,import,iso,snippets

if [ -n "${KUBEHENGE_E2E_VNET:-}" ]; then
    port=$(on pve ls /sys/class/net/vmbr0/brif)
    on pve sed -i "s/bridge-ports none/bridge-ports ${port}/" /etc/network/interfaces
    port=$(on pve2 ls /sys/class/net/vmbr0/brif)
    printf '%s\n' 'auto vmbr0' 'iface vmbr0 inet manual' '    hwaddress 02:00:ac:14:63:02' "    bridge-ports ${port}" \
        '    bridge-stp off' '    bridge-fd 0' 'source /etc/network/interfaces.d/*' |
        docker exec -i kubehenge-e2e-pve2 tee /etc/network/interfaces > /dev/null
    on pve pvesh create /cluster/sdn/zones --zone khzone --type simple --nodes pve2
    on pve pvesh create /cluster/sdn/vnets --vnet "${KUBEHENGE_E2E_VNET}" --zone khzone
    on pve pvesh set /cluster/sdn
    deadline=$(($(date +%s) + 120))
    # shellcheck disable=SC2310 # polled; no bridge is the reload still running.
    until on pve2 test -e "/sys/class/net/${KUBEHENGE_E2E_VNET}"; do
        now=$(date +%s)
        if [ "${now}" -ge "${deadline}" ]; then
            echo "pve2 has no bridge ${KUBEHENGE_E2E_VNET} 2 minutes after the SDN configuration was applied" >&2
            exit 1
        fi
        sleep 2
    done
    cat >> "${work}/env" << EOF
export TF_VAR_workload_bridges='["vmbr0","khzone/${KUBEHENGE_E2E_VNET}"]'
EOF
fi

cat >> "${work}/env" << EOF
export KUBEHENGE_E2E_NODES=pve,pve2 KUBEHENGE_E2E_SHARED_STORAGE=shared
EOF
echo "pve2 joined pve's cluster; storage shared on both; pve2 has ${pve2_mib} MiB of memory"
