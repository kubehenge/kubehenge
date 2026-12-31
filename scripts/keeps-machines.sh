#!/bin/sh
# Prints true when nothing a cluster's machines are made from changed since the release tagged:
# the ClusterClass templates, what they read, what the controller's patches write into machines,
# the image signatures the module passes them, and the minor versions of the Cluster API providers that make machines.
#
#   scripts/keeps-machines.sh <tag>
set -eu

since=$1
chart=charts/kubehenge
git rev-parse -q --verify "${since}^{commit}" > /dev/null
# Every template but those of the controller and the interface counts, so that a new one does.
git diff --quiet "${since}" HEAD -- "${chart}/templates" "${chart}/files" \
    ":(exclude)${chart}/templates/controller.yaml" ":(exclude)${chart}/templates/interface.yaml" \
    ":(exclude)${chart}/templates/networkpolicies.yaml" ":(exclude)${chart}/templates/autoscaler.yaml" \
    ":(exclude)${chart}/templates/templaterefresh.yaml" ":(exclude)${chart}/templates/tokenjobs.yaml" || exit 0
patches=pkg/provisioner/testdata/machine-patches.json
# A release from before the golden file is compared by the script its patches embed.
git cat-file -e "${since}:${patches}" 2> /dev/null || patches=pkg/provisioner/release.sh
git diff --quiet "${since}" HEAD -- "${patches}" || exit 0

# inputs <revision>: the values the release sets for every class, the image signatures and the
# providers' versions, or a failure when one is not found. The rest of values.yaml is the user's own
# or an add-on's.
inputs() {
    values=$(git show "$1:${chart}/values.yaml")
    module=$(git show "$1:management-cluster/talos.tf")
    tested=$(git show "$1:management-cluster/versions.tf")
    classes=$(printf '%s\n' "${values}" | awk '/^[A-Za-z]/ { keep = /^(kubeVip|etcdProxy|podSecurityExempt|talos):/ } keep && !/^[[:space:]]*#/')
    signatures=$(printf '%s\n' "${module}" | awk '/^  image_signatures = \[/, /^  \]/')
    if [ -z "${classes}" ] || [ -z "${signatures}" ]; then
        echo "keeps-machines: no values or image signatures at $1" >&2
        return 1
    fi
    printf '%s\n%s\n' "${classes}" "${signatures}"
    for provider in cluster_api capmox rke2 k3s talos_bootstrap talos_control_plane; do
        minor=$(printf '%s\n' "${tested}" | sed -n "s/^ *${provider} *= *\"\(v[0-9]*\.[0-9]*\)\..*/\1/p")
        if [ -z "${minor}" ]; then
            echo "keeps-machines: no version of ${provider} at $1" >&2
            return 1
        fi
        printf '%s %s\n' "${provider}" "${minor}"
    done
}
now=$(inputs HEAD)
set +e
before=$(inputs "${since}")
found=$?
set -e
[ "${found}" -eq 0 ] || exit 0
[ "${before}" != "${now}" ] || echo true
