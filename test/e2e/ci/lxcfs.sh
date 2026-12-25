#!/bin/sh
# Serves a Proxmox VE container a memory of its own, for up.sh and second-node.sh:
#
#   test/e2e/ci/lxcfs.sh <work directory>
#
# Proxmox VE reads a node's memory from /proc/meminfo, which in a container is the runner's. lxcfs,
# from the same image and run on the runner, serves a container a /proc/meminfo of its cgroup: its
# limit as the total and the memory its processes use. Its mount reaches the runner through the
# shared bind of its directory, as <work directory>/lxcfs/proc/meminfo.
set -eu

work=$(readlink -f "${1:?usage: $0 <work directory>}")
[ ! -r "${work}/lxcfs/proc/meminfo" ] || exit 0
mkdir -p "${work}/lxcfs"
docker run -d --name kubehenge-e2e-lxcfs --privileged --pid=host --cgroupns=host \
    --mount "type=bind,source=${work}/lxcfs,target=/var/lib/lxcfs,bind-propagation=rshared" \
    kubehenge-e2e-pve lxcfs -f /var/lib/lxcfs > /dev/null
deadline=$(($(date +%s) + 30))
until [ -r "${work}/lxcfs/proc/meminfo" ]; do
    now=$(date +%s)
    if [ "${now}" -ge "${deadline}" ]; then
        echo "lxcfs did not mount within 30 seconds" >&2
        docker logs kubehenge-e2e-lxcfs >&2 || true
        exit 1
    fi
    sleep 1
done
