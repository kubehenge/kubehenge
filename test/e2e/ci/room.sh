#!/bin/sh

export runner_mib=15983
export runner_fixed_mib=3379
export qemu_overhead_mib=55
export runner_headroom_mib=512
guest_reserve_mib=192

export balloon_tests='rke2-etcd rke2-machines appliance-upgrade kubeadm talos k3s-machines change-mix'

balloon_floor() {
    floor=$((($1 + guest_reserve_mib + 7) / 8 * 8))
    if [ "${floor}" -ge "$2" ]; then
        floor=$2
    fi
}
