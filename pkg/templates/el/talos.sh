#!/bin/sh
set -eu

target=$1
here=$(cd "$(dirname "$0")" && pwd)
cd "${here}/.."

imager=$(cat "${here}/talos-imager")
out=${PWD}/talos-out
layouts=${PWD}/talos-oci
rm -rf "${out}" "${layouts}"
mkdir "${out}"

# shellcheck source=pkg/templates/el/medium.sh
. el/medium.sh
mount_medium
podman load --input "${medium}/images/00.tar"
mkdir -p "${layouts}/installer-base" "${layouts}/guest-agent"
tar -xf "${medium}/images/01.tar" -C "${layouts}/installer-base"
tar -xf "${medium}/images/02.tar" -C "${layouts}/guest-agent"

set -- --rm -i --network=none \
    -e SOURCE_DATE_EPOCH=1559424892 -e DETERMINISTIC_SEED=1 \
    --volume "${layouts}:/oci:ro,Z" \
    --volume "${out}:/out:Z"
if [ -e "${here}/talos-privileged" ]; then
    set -- "$@" --privileged --volume /dev:/dev
else
    chown 65534:65534 "${out}"
    set -- "$@" --user 65534:65534
fi
podman run "$@" "${imager}" - < "${here}/talos-profile.yaml"

count=$(find "${out}" -maxdepth 1 -name '*.raw' | wc -l)
if [ "${count}" -ne 1 ]; then
    echo "the imager wrote ${count} raw images, not one" >&2
    exit 1
fi
raw=$(find "${out}" -maxdepth 1 -name '*.raw')

# The raw is the profile's disk size plus the imager's own partitions, so it is never the
# template's disk size.
rawsize=$(wc -c < "${raw}")
disksize=$(blockdev --getsize64 "${target}")
if [ "${rawsize}" -gt "${disksize}" ]; then
    echo "the image of ${rawsize} bytes does not fit the disk of ${disksize} bytes" >&2
    exit 1
fi

dd if="${raw}" of="${target}" bs=4M conv=fsync,notrunc
cmp -n "${rawsize}" "${raw}" "${target}"
touch built
