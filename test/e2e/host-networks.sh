#!/bin/sh
# End-to-end test of the installer's choice of network on a Proxmox VE node: for each of three layouts
# of the node's own network it installs the appliance without --bridge, --vlan, --mtu or --gateway,
# checks what it chose, that the interface answers, and removes it. The layouts are a VLAN-aware
# bridge with the node's address on vmbr1.20, a bridge with MTU 9000, and an Open vSwitch bridge with
# the node's address on a tagged internal port.
#
#   test/e2e/host-networks.sh <release archive>
#
# It moves the node's default route, so it runs only in the Proxmox VE container of
# test/e2e/ci/up.sh, through test/e2e/ci/run.sh, which also loads the openvswitch kernel module.
set -eu

release=${1:?usage: $0 <release archive>}
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=common.sh
. "${here}/common.sh"
install=${here}/../../appliance/install.sh
ctid=900
work=$(mktemp -d)
current=

# The last line names what failed, below the node's state.
finish() {
    status=$?
    if [ "${status}" -ne 0 ]; then
        ip addr >&2 || true
        ip route >&2 || true
        if pct status "${ctid}" > /dev/null 2>&1; then
            pct config "${ctid}" >&2 || true
        fi
        printf 'FAIL: %s failed with status %s, its error is above the node'"'"'s state\n' "${current}" "${status}" >&2
    fi
    rm -rf "${work}"
}
trap finish EXIT

current="a gateway in a network namespace behind a veth pair"
step "${current}"
runtime_gateway=$(ip -4 route show default | awk '{ print $3; exit }')
ip netns add kh-gw
ip link add kh-port type veth peer name kh-lan netns kh-gw
ip link add kh-up type veth peer name kh-wan netns kh-gw
ip addr add 172.20.97.1/30 dev kh-up
ip link set kh-up up
ip -n kh-gw link set lo up
ip -n kh-gw addr add 172.20.97.2/30 dev kh-wan
ip -n kh-gw link set kh-wan up
ip -n kh-gw route add default via 172.20.97.1
ip -n kh-gw link set kh-lan mtu 9000 up
ip -n kh-gw addr add 172.20.96.1/24 dev kh-lan
ip -n kh-gw link add link kh-lan name kh-lan.20 type vlan id 20
ip -n kh-gw link set kh-lan.20 mtu 1500 up
ip -n kh-gw addr add 172.20.98.1/24 dev kh-lan.20
ip netns exec kh-gw sysctl -qw net.ipv4.ip_forward=1
ip netns exec kh-gw iptables-nft -t nat -A POSTROUTING -o kh-wan -j MASQUERADE
# The node's default route leads into the namespace, so what comes back out of it takes the
# container runtime's, from a table of its own.
sysctl -qw net.ipv4.conf.all.rp_filter=2
ip rule add dev kh-up lookup 100
ip route add default via "${runtime_gateway}" dev eth0 table 100
iptables-nft -t nat -A POSTROUTING -s 172.20.97.0/30 -o eth0 -j MASQUERADE
printf 'interface=vmbr1\ninterface=vmbr1.20\ninterface=mgmt0\n' > /etc/dnsmasq.d/host-networks.conf
systemctl restart dnsmasq
cp /etc/network/interfaces "${work}/interfaces"

answers() {
    code=$(curl -s --cacert /etc/pve/pve-root-ca.pem -o /dev/null -w '%{http_code}' "https://$1/api/session") || return 1
    [ "${code}" = 401 ]
}

has_mtu() {
    got=$(pct exec "${ctid}" -- cat /sys/class/net/eth0/mtu)
    [ "${got}" = "$1" ] || fail "the appliance's eth0 has MTU ${got}, not $1"
}

# layout <name> <subnet's first three numbers> <tag, or none> <MTU> <interfaces...>: adds the stanzas
# on stdin to the node's network, installs the appliance, checks it and takes both away again.
layout() {
    current=$1 net=$2 tag=$3 mtu=$4
    shift 4
    step "${current}"
    cat "${work}/interfaces" - > /etc/network/interfaces
    ip route del default
    ifup "$@"
    sum=$(sha256sum "${release}" | cut -d ' ' -f 1)
    if ! sh "${install}" --ctid "${ctid}" --ip "${net}.40" --dns "${net}.2" --hostname kubehenge-e2e \
        --storage local --release "${release}" --sha256 "${sum}" --no-pve-entry < /dev/null > "${work}/install.log" 2>&1; then
        cat "${work}/install.log" >&2
        fail "install.sh failed"
    fi
    net0=$(pct config "${ctid}" | sed -n 's/^net0: //p')
    echo "net0: ${net0}"
    case ",${net0}," in
        *,bridge=vmbr1,*) ;;
        *) fail "the appliance is not on vmbr1" ;;
    esac
    got=$(printf '%s\n' "${net0}" | tr , '\n' | sed -n 's/^tag=//p')
    [ "${got:-none}" = "${tag}" ] || fail "the appliance has VLAN tag ${got:-none}, not ${tag}"
    has_mtu "${mtu}"
    until_true 60 "the interface answers at ${net}.40" answers "${net}.40"
    if [ "${mtu}" = 9000 ]; then
        pct exec "${ctid}" -- ping -M 'do' -s 8972 -c 3 -W 5 "${net}.2"
        pct reboot "${ctid}"
        until_true 180 "the interface answers after a restart" answers "${net}.40"
        has_mtu "${mtu}"
    fi
    pct set "${ctid}" --protection 0
    pct stop "${ctid}"
    pct destroy "${ctid}" --purge
    ifdown "$@"
    if command -v ovs-vsctl > /dev/null; then ovs-vsctl --if-exists del-br vmbr1; fi
    if ip link show vmbr1 > /dev/null 2>&1; then ip link del vmbr1; fi
    ip link set kh-port mtu 1500
    cp "${work}/interfaces" /etc/network/interfaces
    ip route replace default via "${runtime_gateway}" dev eth0
}

layout "a VLAN-aware bridge, the node's address on vmbr1.20" 172.20.98 20 1500 kh-port vmbr1 vmbr1.20 << 'EOF'

auto kh-port
iface kh-port inet manual

auto vmbr1
iface vmbr1 inet manual
	bridge-ports kh-port
	bridge-stp off
	bridge-fd 0
	bridge-vlan-aware yes
	bridge-vids 2-4094

auto vmbr1.20
iface vmbr1.20 inet static
	address 172.20.98.2/24
	gateway 172.20.98.1
EOF

layout "a bridge with MTU 9000" 172.20.96 none 9000 kh-port vmbr1 << 'EOF'

auto kh-port
iface kh-port inet manual
	mtu 9000

auto vmbr1
iface vmbr1 inet static
	address 172.20.96.2/24
	gateway 172.20.96.1
	bridge-ports kh-port
	bridge-stp off
	bridge-fd 0
	mtu 9000
EOF

current="installing and starting Open vSwitch"
step "${current}"
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openvswitch-switch > /dev/null
# The image's policy-rc.d keeps a package from starting its services.
if ! { timeout 120 systemctl start openvswitch-switch && systemctl is-active --quiet ovs-vswitchd &&
    ovs-vsctl --retry --timeout=60 show > /dev/null; }; then
    for unit in openvswitch-switch ovsdb-server ovs-vswitchd; do
        systemctl status "${unit}" --no-pager >&2 || true
        journalctl -u "${unit}" -n 30 --no-pager >&2 || true
    done
    fail "Open vSwitch did not come up"
fi

layout "an Open vSwitch bridge, the node's address on an internal port" 172.20.98 20 1500 kh-port vmbr1 mgmt0 << 'EOF'

auto kh-port
iface kh-port inet manual
	ovs_type OVSPort
	ovs_bridge vmbr1

auto vmbr1
iface vmbr1 inet manual
	ovs_type OVSBridge
	ovs_ports kh-port mgmt0

auto mgmt0
iface mgmt0 inet static
	address 172.20.98.2/24
	gateway 172.20.98.1
	ovs_type OVSIntPort
	ovs_bridge vmbr1
	ovs_options tag=20
EOF

step "done"
