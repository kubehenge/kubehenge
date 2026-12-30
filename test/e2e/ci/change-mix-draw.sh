#!/bin/sh
# What the change-mix lane (test/e2e/change-mix.sh) does on a night: the catalogue of changes a user
# makes to a running cluster, and the draw of a distribution and three of its changes from a seed.
# Sourced by change-mix.sh, run.sh, templates.sh, releases.sh and test/unit/change-mix.sh.
#
#   change_mix_seed         sets mix_seed: KUBEHENGE_E2E_CHANGE_SEED, else days since 1970-01-01 UTC
#   change_mix_draw <seed>  sets mix_distribution and mix_changes (three, in the order they run)
#
# The distribution moves on each seed and the changes' places every four, so that over a few weeks
# every change meets every distribution it is drawn for. A change that cannot be undone leaves its
# reverse out.
#
# RKE2 draws no cis-on, which replaces the control plane and the worker at once, and no workers-up,
# which would join pool-add's worker. Either makes five machines, and at RKE2's least size, 4 GiB,
# the runner holds four. rke2-machines scales its workers.
#
# Left out of the catalogue: a node image refresh, which needs a second node template and has its own
# lane (node-image-refresh); a Kubernetes patch upgrade, since the releases the lanes pin hold no
# newer patch of the cluster's minor, and the upgrade lanes move the minor; the control plane's size
# (control-plane-ha); and CIS hardening switched off, which RKE2's upgrade does (workload-cluster.sh).

# The changes, in the order the draw numbers them. cis-on replaces every node, so it is not undone.
change_mix_all='cis-on addon-headlamp addon-monitoring firewall-off workers-up pool-add'

# change_mix_applies <change> <distribution>
change_mix_applies() {
    case $1:$2 in
        cis-on:rke2 | workers-up:rke2) return 1 ;;
        *) ;;
    esac
    case $1 in
        cis-on | addon-headlamp | addon-monitoring | firewall-off | workers-up | pool-add)
            case $2 in
                kubeadm | rke2 | k3s | talos) return 0 ;;
                *) return 1 ;;
            esac
            ;;
        *) return 1 ;;
    esac
}

# change_mix_timeout <change>: the seconds the change, or its undoing, may take to settle.
change_mix_timeout() {
    case $1 in
        cis-on) echo 3600 ;;
        addon-headlamp) echo 900 ;;
        addon-monitoring) echo 1500 ;;
        firewall-off) echo 600 ;;
        workers-up | pool-add) echo 1800 ;;
        *) return 1 ;;
    esac
}

change_mix_seed() {
    mix_seed=${KUBEHENGE_E2E_CHANGE_SEED:-$(($(date -u +%s) / 86400))}
    case ${mix_seed} in
        '' | *[!0-9]*)
            echo "KUBEHENGE_E2E_CHANGE_SEED is a whole number, not '${mix_seed}'" >&2
            return 2
            ;;
        *) ;;
    esac
}

# change_mix_draw <seed>
change_mix_draw() {
    mix_n=$1
    mix_distribution=
    set -- kubeadm rke2 k3s talos
    shift $((mix_n % 4))
    mix_distribution=$1
    mix_rest=$((mix_n / 4))
    mix_left=
    for mix_change in ${change_mix_all}; do
        # shellcheck disable=SC2310 # a change that does not apply is left out.
        if change_mix_applies "${mix_change}" "${mix_distribution}"; then
            mix_left="${mix_left} ${mix_change}"
        fi
    done
    mix_changes=
    mix_round=0
    while [ "${mix_round}" -lt 3 ]; do
        # shellcheck disable=SC2086 # one change per word
        set -- ${mix_left}
        [ $# -gt 0 ] || break
        mix_index=$((mix_rest % $#))
        mix_rest=$((mix_rest / $#))
        mix_next=
        mix_at=0
        for mix_change in "$@"; do
            if [ "${mix_at}" -eq "${mix_index}" ]; then
                mix_changes="${mix_changes:+${mix_changes} }${mix_change}"
            else
                mix_next="${mix_next} ${mix_change}"
            fi
            mix_at=$((mix_at + 1))
        done
        mix_left=${mix_next}
        mix_round=$((mix_round + 1))
    done
}
