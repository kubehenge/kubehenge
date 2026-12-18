#!/bin/sh
# Writes a Talos release's nocloud disk onto the template's disk with Sidero's own imager, from the
# profile the bake wrote beside this script (talos-profile.yaml). The VM has no network: the
# medium's images folder holds the imager, which podman loads under the name in talos-imager, then
# the installer base and the guest agent, which the imager reads as OCI layouts. The bake's files
# are in the directory above this script's, where it works:
#
#   talos.sh <target disk>
set -eu

target=$1
here=$(cd "$(dirname "$0")" && pwd)
cd "${here}/.."

imager=$(cat "${here}/talos-imager")
out=${PWD}/talos-out
layouts=${PWD}/talos-oci
rm -rf "${out}" "${layouts}"
mkdir "${out}"

# The runner pinned and checked the images. They are OCI layout tars in the order the profile reads
# them: the imager, the installer base and the guest agent.
# shellcheck source=pkg/templates/el/medium.sh
. el/medium.sh
mount_medium
podman load --input "${medium}/images/00.tar"
mkdir -p "${layouts}/installer-base" "${layouts}/guest-agent"
tar -xf "${medium}/images/01.tar" -C "${layouts}/installer-base"
tar -xf "${medium}/images/02.tar" -C "${layouts}/guest-agent"

# No network of any kind: the imager has nothing to pull.
set -- --rm -i --network=none \
    -e SOURCE_DATE_EPOCH=1559424892 -e DETERMINISTIC_SEED=1 \
    --volume "${layouts}:/oci:ro,Z" \
    --volume "${out}:/out:Z"
if [ -e "${here}/talos-privileged" ]; then
    # Imagers before v1.13 attach a loop device. This VM is thrown away after the bake.
    set -- "$@" --privileged --volume /dev:/dev
else
    # The imager's image names no user, so it would run as root. Sidero runs it as an ordinary user.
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

# The raw is the profile's disk size plus the imager's own partitions, so it is never the template's
# disk size. The rest of the disk stays as the volume left it, for Talos's data partition.
rawsize=$(wc -c < "${raw}")
disksize=$(blockdev --getsize64 "${target}")
if [ "${rawsize}" -gt "${disksize}" ]; then
    echo "the image of ${rawsize} bytes does not fit the disk of ${disksize} bytes" >&2
    exit 1
fi

# notrunc keeps the length of a target that is a file. It changes nothing on a block device.
dd if="${raw}" of="${target}" bs=4M conv=fsync,notrunc
cmp -n "${rawsize}" "${raw}" "${target}"
touch built
