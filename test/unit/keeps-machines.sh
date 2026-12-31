#!/bin/sh
# Unit test of scripts/keeps-machines.sh, in a repository of its own.
#
#   test/unit/keeps-machines.sh
set -eu

script=$(cd "$(dirname "$0")/../.." && pwd)/scripts/keeps-machines.sh
root=$(mktemp -d)
trap 'rm -rf "${root}"' EXIT
cd "${root}"

commit() {
    git add -A
    git -c user.name=test -c user.email=test@example.invalid -c commit.gpgsign=false commit -qm change
}

failures=0
# prints <want> <what>: commits the change at hand, checks the answer since ${tag} and undoes it.
prints() {
    commit
    got=$(sh "${script}" "${tag}")
    if [ "${got}" != "$1" ]; then
        printf 'FAIL: %s: got "%s", want "%s"\n' "$2" "${got}" "$1"
        failures=$((failures + 1))
    fi
    git reset -q --hard "${tag}"
}

git init -q
mkdir -p charts/kubehenge/templates management-cluster pkg/provisioner/testdata
echo 'script: 1' > pkg/provisioner/release.sh
echo 'spec: 1' > charts/kubehenge/templates/talos.yaml
echo 'image: 1' > charts/kubehenge/templates/controller.yaml
printf 'kubeVip:\n  image: 1\naddons:\n  version: 1\n' > charts/kubehenge/values.yaml
printf 'locals {\n  image_signatures = [\n    "a",\n  ]\n  other = 1\n}\n' > management-cluster/talos.tf
for provider in cluster_api capmox rke2 k3s talos_bootstrap talos_control_plane; do
    printf '    %s = "v1.2.3"\n' "${provider}"
done > management-cluster/versions.tf
commit
git tag v1
tag=v1

echo 'image: 2' > charts/kubehenge/templates/controller.yaml
sed -i 's/version: 1/version: 2/' charts/kubehenge/values.yaml
sed -i 's/other = 1/other = 2/' management-cluster/talos.tf
prints true "a change to nothing machines are made from"
echo 'spec: 2' > charts/kubehenge/templates/talos.yaml
prints "" "a changed class"
echo 'spec: 1' > charts/kubehenge/templates/_new.tpl
prints "" "a new template"
sed -i 's/image: 1/image: 2/' charts/kubehenge/values.yaml
prints "" "a changed value of every class"
sed -i 's/"a"/"b"/' management-cluster/talos.tf
prints "" "changed image signatures"
sed -i 's/capmox = "v1.2.3"/capmox = "v1.2.4"/' management-cluster/versions.tf
prints true "a provider's patch"
sed -i 's/capmox = "v1.2.3"/capmox = "v1.3.0"/' management-cluster/versions.tf
prints "" "a provider's minor"
echo 'script: 2' > pkg/provisioner/release.sh
prints "" "a changed release script since a release without the golden file"
echo 'golden: 1' > pkg/provisioner/testdata/machine-patches.json
prints true "an unchanged release script since a release without the golden file"
mkdir -p pkg/provisioner/testdata
echo 'golden: 1' > pkg/provisioner/testdata/machine-patches.json
commit
git tag v2
tag=v2
echo 'golden: 2' > pkg/provisioner/testdata/machine-patches.json
prints "" "changed machine patches"
echo 'script: 2' > pkg/provisioner/release.sh
prints true "unchanged machine patches"
if sh "${script}" v0 2> /dev/null; then
    echo "FAIL: an unknown tag passed"
    failures=$((failures + 1))
fi

# The repository's own files, so that a pattern which no longer matches them fails here.
if [ "$(cd "$(dirname "${script}")" && sh "${script}" HEAD)" != true ]; then
    echo "FAIL: the repository's own files were not read"
    failures=$((failures + 1))
fi

[ "${failures}" -eq 0 ]
echo "keeps-machines: passed"
