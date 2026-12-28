#!/bin/sh
# Prints true when nothing a cluster's machines are made from changed since the release tagged:
# the ClusterClass templates, what they read, and the image signatures the module passes them.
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

# inputs <revision>: the values the release sets for every class. The rest of values.yaml is the
# user's own or an add-on's.
inputs() {
    values=$(git show "$1:${chart}/values.yaml")
    module=$(git show "$1:management-cluster/talos.tf")
    printf '%s\n' "${values}" | awk '/^[A-Za-z]/ { keep = /^(kubeVip|etcdProxy|podSecurityExempt|talos):/ } keep && !/^[[:space:]]*#/'
    printf '%s\n' "${module}" | awk '/^  image_signatures = \[/, /^  \]/'
}
before=$(inputs "${since}")
now=$(inputs HEAD)
[ "${before}" != "${now}" ] || echo true
