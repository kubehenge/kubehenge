#!/bin/sh
set -eu

here=$(dirname "$0")
chart=${here}/../../../charts/kubehenge
day=${1:-$(($(date -u +%s) / 86400))}
case ${day} in
    '' | *[!0-9]*)
        echo "usage: $0 [days since 1970-01-01]" >&2
        exit 2
        ;;
    *) ;;
esac

pick() {
    pick_n=$1
    shift
    shift $((pick_n % $#))
    picked=$1
}
cnis() {
    cnis_file=${chart}/templates/$1.yaml
    cnis_all='' cnis_own='' cnis_in=false cnis_all_done=false cnis_own_done=false
    while IFS= read -r cnis_line; do
        case ${cnis_line} in
            *'- name: cni') cnis_in=true ;;
            *) ;;
        esac
        [ "${cnis_in}" = true ] || continue
        if [ "${cnis_all_done}" = false ]; then
            case ${cnis_line} in
                *enum:*)
                    cnis_all=${cnis_line##*\[}
                    cnis_all=${cnis_all%%\]*}
                    while :; do
                        case ${cnis_all} in
                            *,*) cnis_all="${cnis_all%%,*} ${cnis_all#*,}" ;;
                            *) break ;;
                        esac
                    done
                    cnis_all_done=true
                    ;;
                *) ;;
            esac
        fi
        if [ "${cnis_own_done}" = false ]; then
            case ${cnis_line} in
                *default:*)
                    # shellcheck disable=SC2086 # the line's blank-separated fields, as awk reads them
                    set -- ${cnis_line}
                    cnis_own=${2:-}
                    cnis_own_done=true
                    ;;
                *include*) cnis_own_done=true ;;
                *) ;;
            esac
        fi
        if [ "${cnis_all_done}" = true ] && [ "${cnis_own_done}" = true ]; then break; fi
    done < "${cnis_file}"
    [ -n "${cnis_all}" ] || {
        echo "no CNIs found in ${cnis_file}" >&2
        exit 1
    }
    others='' count=0
    for cni in ${cnis_all}; do
        if [ "${cni}" != "${cnis_own:-cilium}" ]; then
            others="${others}${cni} "
            count=$((count + 1))
        fi
    done
}
# jq -j prints no line ends, which jq on Windows ends with CR LF.
oses=$(jq -j '(.default | "\(.family)-\(.release)") as $d | .available[] | select(. != $d) | . + " "' "${chart}/files/node-oses.json")
[ -n "${oses}" ] || {
    echo "no node OS but the default in ${chart}/files/node-oses.json" >&2
    exit 1
}

lanes_json=$("${here}/scope.sh" --all)
lanes=${lanes_json#\[\"}
lanes=${lanes%\"\]}
while :; do
    case ${lanes} in
        *'", "'*) lanes="${lanes%%\", \"*} ${lanes#*\", \"}" ;;
        *) break ;;
    esac
done
# One distribution a night runs dual-stack, on a CNI of its class. RKE2 and k3s run it as the half
# of their lifecycle that upgrades and replaces nodes.
pick "${day}" kubeadm rke2-machines k3s-machines talos
dual=${picked}
cnis "${dual%-machines}"
# shellcheck disable=SC2086 # one CNI per word
pick $((day / 4)) ${cnis_all}
dual=${dual}+${picked}
pick $((day / 12)) dual-stack ipv6-first
dual=${dual}+${picked}
pick "${day}" management-cluster management-cluster management-cluster management-cluster+dual-stack
management=${picked}
variants=
i=0
for distribution in kubeadm rke2 k3s talos; do
    n=$((day + i))
    cnis "${distribution}"
    # shellcheck disable=SC2086 # one CNI per word
    pick "${n}" ${others}
    name=${distribution}+${picked}
    if [ "${distribution}" != talos ]; then
        # shellcheck disable=SC2086 # one node OS per word
        pick $((n / (count * 2))) ${oses}
        name=${name}+${picked}
    fi
    [ $((n / count % 2)) = 1 ] || name=${name}+cis-off
    case ${distribution} in
        rke2 | k3s) name=${name}+github-releases ;;
        *) ;;
    esac
    for lane in ${lanes}; do
        first=${lane%%,*}
        case ${first} in
            "${distribution}" | "${distribution}"-etcd | "${distribution}"-machines | "${distribution}"-addons-?)
                variants="${variants} ${first}${name#"${distribution}"}${lane#"${first}"}"
                ;;
            *) ;;
        esac
    done
    i=$((i + 1))
done

# shellcheck disable=SC2086 # one test per word
jq -c --arg management "${management}" '["^appliance,management-cluster", "^appliance\\+(proxy|tls-inspection|proxy-inspecting)", "^node-image-refresh$", "^k3s-etcd.*cluster-mesh", "^kubeadm\\+.*rocky-10"] as $long
    | (map(if . == "appliance,management-cluster" then "appliance," + $management else . end) + $ARGS.positional) | sort_by(. as $l | [$long | to_entries[] | select(.value as $p | $l | test($p)) | .key] | first // ($long | length))' --args management-cluster-upgrade rancher control-plane-ha two-nodes appliance-upgrade management-grow offline-templates change-mix host-networks appliance+recreate-bucket appliance+recreate-volume appliance+dead-host "${dual}" appliance+tls-inspection k3s-addons-a+tls-inspection appliance+tls-inspection-recovery appliance+proxy k3s-addons-a+proxy appliance+proxy-inspecting k3s-addons-a+proxy-inspecting ${variants} << EOF
${lanes_json}
EOF
