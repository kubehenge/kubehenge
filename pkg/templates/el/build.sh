#!/bin/sh
# Builds a Talos template in the bake's builder, a VM of the family's own cloud image that has no
# network device: it installs podman from the medium and hands the disk to talos.sh. It works in the
# directory holding the bake's files, the parent of its own:
#
#   build.sh talos
set -eu

target=/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi0

cd "$(dirname "$0")/.."
# shellcheck source=pkg/templates/el/medium.sh
. el/medium.sh
mount_medium
medium_repository /etc/yum.repos.d

dnf -y install --setopt=install_weak_deps=False podman crun
exec sh el/talos.sh "${target}"
