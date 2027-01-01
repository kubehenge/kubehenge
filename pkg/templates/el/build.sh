#!/bin/sh
set -eu

target=/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi0

cd "$(dirname "$0")/.."
# shellcheck source=pkg/templates/el/medium.sh
. el/medium.sh
mount_medium
medium_repository /etc/yum.repos.d

dnf -y install --setopt=install_weak_deps=False podman crun
exec sh el/talos.sh "${target}"
