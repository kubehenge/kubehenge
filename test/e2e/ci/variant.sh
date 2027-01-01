#!/bin/sh
variant() {
    variant_test=${1%%+*}
    [ "$1" != "${variant_test}" ] || return 0
    if [ "${variant_test}" = sites-proof ]; then
        variant_sites=
        variant_outage=
        for variant_option in $(printf '%s' "${1#*+}" | tr + ' '); do
            case ${variant_option} in
                outage) variant_outage=1 ;;
                upgrade-kubeadm | upgrade-rke2 | upgrade-k3s | upgrade-talos) variant_sites="${variant_sites} ${variant_option#upgrade-}" ;;
                *)
                    echo "unknown option ${variant_option} of test ${variant_test}" >&2
                    return 2
                    ;;
            esac
        done
        printf "export KUBEHENGE_E2E_SITES_UPGRADE='%s'\n" "${variant_sites# }"
        printf "export KUBEHENGE_E2E_SITES_OUTAGE='%s'\n" "${variant_outage}"
        return 0
    fi
    variant_distribution=${variant_test%-addons-?}
    case ${variant_distribution} in
        kubeadm | rke2 | k3s | talos) variant_workload=true ;;
        rke2-etcd | rke2-machines | k3s-etcd | k3s-machines)
            variant_distribution=${variant_distribution%-*}
            variant_workload=true
            ;;
        *) variant_workload=false ;;
    esac
    variant_network=
    variant_ifs=${IFS}
    IFS=+
    # shellcheck disable=SC2086 # split on IFS, set to + for the options.
    set -- ${1#*+}
    IFS=${variant_ifs}
    for variant_option in "$@"; do
        case ${variant_option} in
            '' | *[!a-z0-9.-]*)
                echo "option '${variant_option}' of test ${variant_test} is not a word of a-z, 0-9, . and -" >&2
                return 2
                ;;
            *) ;;
        esac
        case ${variant_option} in
            management-*)
                case ${variant_option#management-} in
                    '' | 0* | *[!0-9]*)
                        echo "option ${variant_option} of test ${variant_test} is not management-<MiB>" >&2
                        return 2
                        ;;
                    *) ;;
                esac
                if [ "${variant_test}" = appliance ] || [ "${variant_test}" = appliance-upgrade ]; then
                    echo "the appliance sets its management node up itself, so ${variant_test} takes no ${variant_option}" >&2
                    return 2
                fi
                printf 'export KUBEHENGE_E2E_MANAGEMENT_MEMORY=%s\n' "${variant_option#management-}"
                continue
                ;;
            *) ;;
        esac
        case ${variant_option} in
            tls-inspection | tls-inspection-recovery | proxy | proxy-inspecting)
                if [ "${variant_option}" = tls-inspection-recovery ] && [ "${variant_test}" != appliance ]; then
                    echo "only the appliance sets the Site CA after a failed setup, so ${variant_test} takes no ${variant_option}" >&2
                    return 2
                fi
                if [ "${variant_test}" != appliance ] && [ "${variant_workload}" = false ]; then
                    echo "test ${variant_test} takes no ${variant_option}" >&2
                    return 2
                fi
                if [ -n "${variant_network}" ]; then
                    echo "option ${variant_option} of test ${variant_test} is a second way out, after ${variant_network}" >&2
                    return 2
                fi
                variant_network=${variant_option}
                printf 'export KUBEHENGE_E2E_EGRESS=%s\n' "${variant_option}"
                continue
                ;;
            *) ;;
        esac
        case ${variant_option} in
            recreate-bucket | recreate-volume)
                if [ "${variant_test}" != appliance ]; then
                    echo "only the appliance recreates its management cluster, so ${variant_test} takes no ${variant_option}" >&2
                    return 2
                fi
                printf 'export KUBEHENGE_E2E_RECREATE=%s\n' "${variant_option#recreate-}"
                continue
                ;;
            *) ;;
        esac
        if [ "${variant_option}" = dead-host ]; then
            if [ "${variant_test}" != appliance ]; then
                echo "only the appliance replaces a management node whose Proxmox VE node is gone, so ${variant_test} takes no dead-host" >&2
                return 2
            fi
            echo 'export KUBEHENGE_E2E_DEAD_HOST=true'
            continue
        fi
        if [ "${variant_workload}" = false ]; then
            echo "test ${variant_test} takes no option but management-<MiB> or, for appliance, recreate-bucket, recreate-volume or dead-host, not ${variant_option}" >&2
            return 2
        fi
        case ${variant_option} in
            flannel | canal | calico | cilium) printf 'export KUBEHENGE_E2E_CNI=%s\n' "${variant_option}" ;;
            cis-off) echo 'export KUBEHENGE_E2E_CIS=false' ;;
            dual-stack) echo 'export KUBEHENGE_E2E_IP_FAMILIES=IPv4,IPv6' ;;
            ipv6-first) echo 'export KUBEHENGE_E2E_IP_FAMILIES=IPv6,IPv4' ;;
            github-releases)
                case ${variant_distribution} in
                    rke2 | k3s) echo 'export KUBEHENGE_E2E_RELEASES=github' ;;
                    *)
                        echo "${variant_distribution} nodes download no RKE2 or k3s release, so ${variant_test} takes no github-releases" >&2
                        return 2
                        ;;
                esac
                ;;
            [a-z]*-[0-9]*)
                if [ "${variant_distribution}" = talos ]; then
                    echo "Talos nodes run Talos, not ${variant_option}" >&2
                    return 2
                fi
                printf 'export KUBEHENGE_E2E_NODE_OS=%s\n' "${variant_option}"
                ;;
            *)
                echo "unknown option ${variant_option} of test ${variant_test}" >&2
                return 2
                ;;
        esac
    done
}
