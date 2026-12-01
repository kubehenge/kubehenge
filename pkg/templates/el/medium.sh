#!/bin/sh
# Sourced by offline.sh and node.sh. The bake's VM has no network device: its second CD, the medium,
# holds every package it installs in a repository of its own, with the keys that sign them, the
# tools image's compose files and a kubeadm node's images (the runner downloaded and checked them).

medium=/run/medium

# mount_medium: the medium, read-only, at ${medium}. Labelled as container content, which a build's
# containers may read under SELinux and a CD's files otherwise are not.
mount_medium() {
    mkdir -p "${medium}"
    mountpoint -q "${medium}" ||
        mount -o ro,context=system_u:object_r:container_file_t:s0 -L kubemedium "${medium}"
}

# medium_repository <repositories>: the medium's repository, the only one in the directory, whose
# packages are checked against the keys the medium carries.
medium_repository() {
    keys=''
    for key in "${medium}"/repo/*.asc; do
        keys="${keys} file://${key}"
    done
    rm -f "$1"/*.repo
    cat > "$1/kubehenge-medium.repo" << EOF
[kubehenge-medium]
name=Kubehenge medium
baseurl=file://${medium}/repo
enabled=1
gpgcheck=1
gpgkey=${keys# }
EOF
}
