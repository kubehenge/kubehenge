#!/bin/sh
set -eu

work=$(readlink -f "${1:?usage: $0 <work directory>}")
self=$(readlink -f "$0")
here=$(dirname "${self}")
repo=$(readlink -f "${here}/../../..")
# shellcheck source=templates.sh
. "${here}/templates.sh"
# shellcheck source=/dev/null
. "${work}/env"
kubernetes_versions "${repo}"
[ -x "${repo}/dist/kubehenge" ] || make -s -C "${repo}" build
# shellcheck disable=SC2310 # the pool may exist already.
pve pvesh create /pools --poolid kubehenge-templates > /dev/null 2>&1 || true

nics=${work}/offline-nics.txt
: > "${nics}"
watch_nics() {
    while :; do
        # shellcheck disable=SC2310 # a failed look is tried again two seconds later.
        pve sh -c 'grep -H "^net[0-9]" /etc/pve/qemu-server/*.conf 2> /dev/null || true' >> "${nics}" 2> /dev/null || true
        sleep 2
    done
}
watch_nics &
watcher=$!
trap 'kill "${watcher}" 2> /dev/null || true' EXIT

lines=$(
    oses=$(jq -r '.available[], .fips[]' "${repo}/charts/kubehenge/files/node-oses.json" | tr -d '\r')
    for os in ${oses}; do
        case ${os} in
            *-fips) echo "rke2 --node-os ${os}" ;;
            *)
                echo "rke2 --node-os ${os}"
                echo "k3s --node-os ${os}"
                echo "kubeadm --kubernetes-version ${to} --node-os ${os}"
                ;;
        esac
    done
)

printf '%s\n' "${lines}" | while IFS= read -r options; do
    echo "== ${options}"
    # shellcheck disable=SC2086,SC2310 # one option or argument per word, and its failure is the message below
    out=$(template ${options} 2>&1) || {
        printf '%s\n' "${out}"
        echo "template ${options} was not made" >&2
        exit 1
    }
    printf '%s\n' "${out}"
    id=$(printf '%s\n' "${out}" | sed -n 's/^template .* is VM \([0-9][0-9]*\)\( (.*)\)\{0,1\}$/\1/p' | tail -n 1)
    [ -n "${id}" ] || {
        echo "no VM ID for template ${options}" >&2
        exit 1
    }
    os=${options##*--node-os }
    os=${os%% *}
    entry=$("${repo}/dist/kubehenge" template list | awk -v id="${id}" '$1 == id')
    tags=$(printf '%s\n' "${entry}" | awk '{ gsub(";", "\n", $4); print $4 }')
    hardware=$(printf '%s\n' "${entry}" | awk '{ print $5 }')
    if ! printf '%s\n' "${tags}" | grep -qx "${options%% *}-.*${os}.*" ||
        ! printf '%s\n' "${tags}" | grep -q '^build-' || [ -z "${hardware}" ]; then
        echo "the listing does not show template ${options} with its line, node OS, build and hardware: ${entry:-nothing}" >&2
        exit 1
    fi
    conf=$(pve cat "/etc/pve/qemu-server/${id}.conf")
    if printf '%s\n' "${conf}" | grep -q '^net[0-9]'; then
        echo "template ${options} has a network device" >&2
        exit 1
    fi
    printf '%s\n' "${conf}" | grep -q '^template: 1' || {
        echo "VM ${id} is no template" >&2
        exit 1
    }
    echo "template ${options}: VM ${id}, no network device, listed as: ${entry}"
    pve qm destroy "${id}" --purge > /dev/null
done

if [ -s "${nics}" ]; then
    cat "${nics}" >&2
    echo "a VM had a network device while the templates were baked" >&2
    exit 1
fi
echo "every template was baked in a VM with no network device"
