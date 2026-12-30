#!/bin/sh

medium=/run/medium

# Under SELinux a build's containers cannot read a CD's files unless labelled as container content.
mount_medium() {
    mkdir -p "${medium}"
    mountpoint -q "${medium}" ||
        mount -o ro,context=system_u:object_r:container_file_t:s0 -L kubemedium "${medium}"
}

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
