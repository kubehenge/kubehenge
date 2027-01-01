#!/bin/sh
set -eu

target=/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi0

distribution=$1
kubernetes=${2:-}
cd "$(dirname "$0")/.."
# shellcheck source=pkg/templates/el/medium.sh
. el/medium.sh
mount_medium
medium_repository /etc/yum.repos.d

dnf -y install --setopt=install_weak_deps=False podman crun rpm-ostree bootc ostree skopeo

install -D -m 0755 "${medium}/tools/usr/libexec/bootc-base-imagectl" /usr/libexec/bootc-base-imagectl
mkdir -p /usr/share/doc/bootc-base-imagectl
cp -R "${medium}/tools/usr/share/doc/bootc-base-imagectl/." /usr/share/doc/bootc-base-imagectl/
restorecon -R /usr/libexec/bootc-base-imagectl /usr/share/doc/bootc-base-imagectl

rm -rf rootfs
/usr/libexec/bootc-base-imagectl build-rootfs --manifest=kubehenge-node "${PWD}/rootfs"
podman build --file el/base.Containerfile --tag localhost/kubehenge-base:build .
rm -rf rootfs

podman build --volume "${medium}:${medium}:ro" --file el/Containerfile \
    --build-arg "DISTRIBUTION=${distribution}" --build-arg "KUBERNETES=${kubernetes}" \
    --tag localhost/kubehenge-node:build .

podman run --rm --privileged --pid=host --volume /dev:/dev --volume /var/lib/containers:/var/lib/containers \
    --security-opt label=type:unconfined_t localhost/kubehenge-node:build \
    bootc install to-disk --wipe --generic-image "${target}"
touch built
