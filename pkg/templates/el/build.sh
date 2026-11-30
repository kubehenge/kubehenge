#!/bin/sh
# Builds a Talos template in the bake's builder, a VM of the family's own cloud image: it installs
# podman and hands the disk to talos.sh. Talos keeps the network the other distributions' builds no
# longer have, and so the family's mirrors (mirrors.sh). It works in the directory holding the
# bake's files, the parent of its own:
#
#   build.sh talos
set -eu

target=/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi0

cd "$(dirname "$0")/.."
# shellcheck source=pkg/templates/el/mirrors.sh
. el/mirrors.sh

# dnf and rpm-ostree stay on one mirror from the mirror list until it serves under 1000 bytes/s, and
# one serving 50 kB/s keeps a bake past its timeout. Under 100 kB/s they move to the next mirror; a
# bake that slow on average would not finish in time anyway.
sed -i '/^\[/a minrate=100k' /etc/yum.repos.d/*.repo
read -r release < el/release
pin_release /etc/yum.repos.d "${release}"

# A mirror serving a broken repomd.xml is left for the next (mirrors.sh).
mirrors=${PWD}/mirrors
mkdir -p "${mirrors}"
use_metalinks /etc/yum.repos.d
use_vault el/vault "${mirrors}"
fetch_mirrors "${mirrors}"
drop_stale_mirrors el/vault "${mirrors}"
point_at_mirrors /etc/yum.repos.d "${mirrors}"

# Sidero's pinned imager writes the disk (talos.sh), which needs podman and the network.
from_repositories /etc/yum.repos.d "${mirrors}" dnf -y install podman
exec sh el/talos.sh "${target}"
