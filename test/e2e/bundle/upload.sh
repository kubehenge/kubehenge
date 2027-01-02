#!/bin/sh
# shellcheck disable=SC2310 # the helpers end with could_not_run or report through proof, never through set -e
set -eu

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"
bundle_init "${1:?usage: $0 <work directory>}"
# shellcheck source=/dev/null
. "${work}/env"
: "${KUBEHENGE_PROXMOX_CA:?}"

runner=172.21.99.1
api=https://pve:8006/api2/json/nodes/pve/storage/local
proxy_log=${dir}/proxy.log
files=${dir}/files

cleanup() {
    pve pvesh set /cluster/options --delete http_proxy > /dev/null 2>&1 || true
    stop_servers
}
trap cleanup EXIT

# The template builder's roles of management-cluster/proxmox.tf.
pve pveum role add ProofFiles --privs 'Datastore.Allocate Datastore.AllocateTemplate Datastore.Audit' ||
    could_not_run "adding the files role"
pve pveum role add ProofNetwork --privs 'Sys.AccessNetwork Sys.Audit' || could_not_run "adding the network role"
pve pveum user add proof@pve || could_not_run "adding the user"
pve pveum acl modify /storage/local --users proof@pve --roles ProofFiles --propagate 0 ||
    could_not_run "granting the files role"
pve pveum acl modify /nodes/pve --users proof@pve --roles ProofNetwork --propagate 0 ||
    could_not_run "granting the network role"
secret=$(pve pveum user token add proof@pve refresh --privsep 0 --output-format json | jq -r .value)
[ -n "${secret}" ] || could_not_run "making the token"

call() {
    curl -sS --max-time 900 --cacert "${KUBEHENGE_PROXMOX_CA}" \
        -H "Authorization: PVEAPIToken=proof@pve!refresh=${secret}" -w '\n%{http_code}' "$@" 2>&1 || true
}

finished() {
    finished_upid=$(printf '%s' "$1" | head -n 1 | jq -r '.data // empty' 2> /dev/null || true)
    if [ -z "${finished_upid}" ]; then
        printf 'refused: %s' "$(printf '%s' "$1" | tr '\n' ' ')"
        return 0
    fi
    finished_tries=0
    while :; do
        finished_state=$(pve pvesh get "/nodes/pve/tasks/${finished_upid}/status" --output-format json)
        [ "$(printf '%s' "${finished_state}" | jq -r .status)" = running ] || break
        finished_tries=$((finished_tries + 1))
        [ "${finished_tries}" -lt 600 ] || could_not_run "task ${finished_upid} did not end"
        sleep 1
    done
    printf '%s' "${finished_state}" | jq -j .exitstatus
}

stored() { pve sh -c 'stat -c %s "/var/lib/vz/import/$1" 2> /dev/null || echo absent' sh "$1"; }

mkdir -p "${files}"
dd if=/dev/urandom of="${files}/proof.raw" bs=1M count=1024 status=none || could_not_run "writing the raw image"
docker cp "${files}/proof.raw" kubehenge-e2e-pve:/tmp/proof.raw
pve qemu-img convert -f raw -O qcow2 /tmp/proof.raw /tmp/proof.qcow2 || could_not_run "writing the qcow2 image"
docker cp kubehenge-e2e-pve:/tmp/proof.qcow2 "${files}/proof.qcow2"
pve rm /tmp/proof.raw /tmp/proof.qcow2

refuser "${runner}" 3199 403 "${proxy_log}"
fileserver "${runner}" 8091 "${files}" "${dir}/files.log"
: > "${proxy_log}"
pve pvesh set /cluster/options --http_proxy "http://${runner}:3199" || could_not_run "setting the datacenter proxy"

upload() {
    upload_sum=$3
    answer=$(call -F content=import -F "checksum=${upload_sum}" -F checksum-algorithm=sha256 \
        -F "filename=@${files}/$1;filename=$2" "${api}/upload")
    ended=$(finished "${answer}")
}

peak=${dir}/peak
pve rm -f /tmp/proof.stop
pve sh -c 'most=0
    while [ ! -e /tmp/proof.stop ]; do
        now=$(du -cb /var/tmp/pveupload-* 2> /dev/null | tail -n 1 | cut -f 1)
        [ "${now:-0}" -le "$most" ] || most=$now
        sleep 0.1
    done
    echo "$most"' > "${peak}" &
sampler=$!

n=1
for format in qcow2 raw; do
    sum=$(sha256sum "${files}/proof.${format}" | cut -d ' ' -f 1)
    size=$(stat -c %s "${files}/proof.${format}")
    upload "proof.${format}" "proof-good.${format}" "${sum}"
    have=$(stored "proof-good.${format}")
    verdict=fails
    if [ "${ended}" = OK ] && [ "${have}" = "${size}" ] && ! grep -q '^REQUEST [A-Z]* [^/]' "${proxy_log}"; then
        verdict=holds
    fi
    proof "3.${n}" "a ${format} disk goes in by upload as import content with a checksum, today's roles, behind a proxy that refuses all" \
        "${verdict}" "task: ${ended}; stored ${have} of ${size} bytes; proxy asked: $(asked "${proxy_log}")"
    pve rm -f "/var/lib/vz/import/proof-good.${format}"
    n=$((n + 1))
done
pve touch /tmp/proof.stop
wait "${sampler}" || true

upload proof.qcow2 proof-bad.qcow2 "$(printf '0%.0s' $(seq 64))"
have=$(stored proof-bad.qcow2)
verdict=fails
[ "${ended}" = OK ] || [ "${have}" != absent ] || verdict=holds
proof 3.3 "an upload with a wrong checksum is refused and leaves nothing" "${verdict}" "task: ${ended}; stored: ${have}"

size=$(stat -c %s "${files}/proof.qcow2")
most=$(cat "${peak}")
free=$(pve df -B1 --output=avail /var/tmp | tail -n 1 | tr -d ' ')
verdict=fails
[ "${most:-0}" -lt $((size / 2)) ] || verdict=holds
proof 3.4 "while it runs, an upload takes the file's size on the node's root disk in /var/tmp besides the storage" \
    "${verdict}" "peak ${most:-0} bytes in /var/tmp for files of up to ${size} bytes; ${free} bytes free there"

n=5
for scheme in http https; do
    : > "${proxy_log}"
    answer=$(call --data-urlencode content=import --data-urlencode "filename=proof-url-${scheme}.qcow2" \
        --data-urlencode "url=${scheme}://${runner}:8091/proof.qcow2" "${api}/download-url")
    ended=$(finished "${answer}")
    verdict=fails
    if [ "${ended}" != OK ] && grep -q '^REQUEST' "${proxy_log}"; then verdict=holds; fi
    proof "3.${n}" "download-url over ${scheme} sends even a local address to the datacenter proxy" "${verdict}" \
        "task: ${ended}; proxy asked: $(asked "${proxy_log}")"
    n=$((n + 1))
done
echo "NOT COVERED 3.7 upload to NFS: the lanes have no NFS storage" | tee -a "${out}"
