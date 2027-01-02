#!/bin/sh
set -eu

here=$(dirname "$0")
ci=${here}/../e2e/ci
work=$(mktemp -d)
repo=$(mktemp -d)
trap 'rm -rf "${work}" "${repo}"' EXIT
nl='
'

failures=0
lanes_for() {
    printf '%s\n' "$1" > "${work}/paths"
    sh "${ci}/scope.sh" < "${work}/paths" > "${work}/lanes"
    read -r list < "${work}/lanes"
}
has() {
    case $1 in
        *[\",]"$2"[\",]*) return 0 ;;
        *) return 1 ;;
    esac
}
compact() {
    while :; do
        case ${list} in
            *', '*) list="${list%%, *},${list#*, }" ;;
            *) break ;;
        esac
    done
}
contains() {
    while IFS= read -r contains_line || [ -n "${contains_line}" ]; do
        case ${contains_line} in
            *"$2"*) return 0 ;;
            *) ;;
        esac
    done < "$1"
    return 1
}

expect() {
    lanes_for "$1"
    # shellcheck disable=SC2310 # its status is the answer.
    if has "${list}" "$2"; then got=yes; else got=no; fi
    if [ "${got}" != "$3" ]; then
        printf 'FAIL: %s: %s in %s, want %s\n' "$1" "$2" "${list}" "$3"
        failures=$((failures + 1))
    fi
}

expect test/e2e/appliance-upgrade.sh appliance-upgrade yes
expect test/e2e/appliance-upgrade.sh appliance no
expect test/e2e/appliance.sh appliance-upgrade no
expect test/e2e/management-grow.sh management-grow yes
expect test/e2e/management-grow.sh appliance-upgrade no
expect test/e2e/appliance-upgrade.sh management-grow no
expect test/e2e/rancher.sh rancher yes
expect test/e2e/rancher.sh two-nodes no
expect test/e2e/two-nodes.sh two-nodes yes
expect test/e2e/ci/second-node.sh two-nodes yes
expect test/e2e/ci/second-node.sh rancher no
expect test/e2e/control-plane-ha.sh control-plane-ha yes
expect test/e2e/control-plane-ha.sh rancher no
expect test/e2e/management-cluster-upgrade.sh management-cluster-upgrade yes
expect test/e2e/management-cluster-upgrade.sh management-cluster no
expect test/e2e/lib.sh management-cluster-upgrade yes
expect test/e2e/management-cluster.sh management-cluster-upgrade yes
expect pkg/provisioner/rancher.go rancher yes
expect pkg/provisioner/rancher.go k3s-etcd yes
expect pkg/provisioner/rancher.go k3s-machines yes
expect test/e2e/workload-cluster.sh rke2-etcd yes
expect test/e2e/workload-cluster.sh rke2-machines yes
expect pkg/provisioner/hooks.go rancher yes
expect pkg/provisioner/placement.go two-nodes yes
expect pkg/provisioner/addons.go two-nodes yes
expect pkg/provisioner/snapshots.go two-nodes yes
expect pkg/pve/failover.go two-nodes yes
expect pkg/cli/pveproxy.go two-nodes yes
expect pkg/provisioner/placement.go rancher no
expect pkg/provisioner/hagroups.go two-nodes yes
expect charts/kubehenge/files/kube-vip-credentials.sh control-plane-ha yes
expect management-cluster/versions.tf management-cluster-upgrade yes
expect management-cluster/versions.tf kubeadm yes
expect pkg/provisioner/operator.go management-cluster-upgrade yes
expect scripts/helm-addon-patches/pin-charts-by-digest.patch management-cluster-upgrade yes
expect pkg/provisioner/turtles.go rancher yes
expect pkg/provisioner/turtles.go k3s-etcd yes
expect pkg/provisioner/rancher_test.go rancher yes
expect pkg/provisioner/turtles_test.go rancher yes
expect charts/kubehenge/rancher_test.go rancher yes
expect charts/kubehenge/rancher_test.go k3s-etcd no
expect charts/kubehenge/chart_test.go rancher no
expect pkg/provisioner/cluster_test.go rancher no
expect test/e2e/cluster-mesh.sh cluster-mesh yes
expect test/e2e/cluster-mesh.sh k3s-etcd yes
expect test/e2e/cluster-mesh.sh k3s-machines no
expect test/e2e/autoscaler.sh autoscaler yes
expect test/e2e/autoscaler.sh k3s-addons-b yes
expect test/e2e/autoscaler.sh k3s-addons-a no
expect test/e2e/services.sh services yes
expect test/e2e/services-common.sh services yes
mkdir -p "${work}/pieces/ci"
cp "${ci}/scope.sh" "${work}/pieces/ci/"
touch "${work}/pieces/services-common.sh" "${work}/pieces/services-piece.sh"
real_ci=${ci}
ci=${work}/pieces/ci
expect test/e2e/services-piece.sh services-piece yes
expect test/e2e/services-piece.sh services no
expect test/e2e/services-common.sh services-piece yes
expect charts/kubehenge/templates/talos.yaml services-piece yes
ci=${real_ci}
expect charts/kubehenge/templates/talos.yaml services yes
expect test/e2e/appliance.sh appliance yes
expect test/e2e/appliance.sh management-cluster yes
expect test/e2e/management-cluster.sh appliance yes
expect test/e2e/workload-cluster.sh cluster-mesh yes
expect test/e2e/workload-cluster.sh appliance no
expect charts/kubehenge/values.yaml rancher yes
for t in rancher two-nodes control-plane-ha management-cluster-upgrade appliance-upgrade management-grow change-mix host-networks; do
    expect pkg/provisioner/cluster.go "${t}" no
    [ "${t}" = rancher ] || expect charts/kubehenge/values.yaml "${t}" no
    expect test/e2e/common.sh "${t}" no
    expect docs/testing.md "${t}" no
    expect test/e2e/workload-cluster.sh "${t}" no
    expect test/e2e/ci/nightly.sh "${t}" no
done

expect_lanes() {
    lanes_for "$1"
    compact
    if [ "${list}" != "$2" ]; then
        printf 'FAIL: %s: %s, want %s\n' "$1" "${list}" "$2"
        failures=$((failures + 1))
    fi
}
sh "${ci}/scope.sh" --all > "${work}/all"
read -r all < "${work}/all"
list=${all}
compact
want_all=${list}
expect_small() {
    expect_lanes "$1" "[${appliance_lane},\"rke2-machines\",\"kubeadm\",\"k3s-machines\",\"talos\"]"
}
expect_all() {
    expect_lanes "$1" "${want_all}"
}
expect_each() {
    each_path=$1
    each_want=$2
    shift 2
    lanes_for "${each_path}"
    each_wrong=''
    for each_test in "$@"; do
        # shellcheck disable=SC2310 # its status is the answer.
        if has "${list}" "${each_test}"; then got=yes; else got=no; fi
        [ "${got}" = "${each_want}" ] || each_wrong="${each_wrong}${each_test} "
    done
    if [ -n "${each_wrong}" ]; then
        printf 'FAIL: %s: %s in %s, want %s\n' "${each_path}" "${each_wrong}" "${list}" "${each_want}"
        failures=$((failures + 1))
    fi
}
appliance_lane='"appliance,management-cluster"'
workload_tests='kubeadm kubeadm-addons-a kubeadm-addons-b kubeadm-addons-c rke2-etcd rke2-machines rke2-addons-a rke2-addons-b rke2-addons-c rke2-addons-d k3s-etcd k3s-machines k3s-addons-a k3s-addons-b talos talos-addons-a talos-addons-b talos-addons-c'

tls_lane='"appliance+tls-inspection"'
expect_lanes test/e2e/ci/egress.sh "[${tls_lane}]"
expect_lanes pkg/appliance/proxy.go "[${appliance_lane},${tls_lane}]"
expect_lanes pkg/ui/sitecaroll.go "[${appliance_lane},\"k3s-machines\",${tls_lane}]"
expect_lanes pkg/provisioner/siteca_test.go '[]'
expect_lanes pkg/appliance/proxy_test.go '[]'
expect_lanes test/unit/egress.sh '[]'
for path in pkg/provisioner/egress.go pkg/provisioner/siteca.go pkg/provisioner/sitecasettle.go pkg/templates/proxy.go \
    pkg/templates/sitecache.go pkg/cli/proxyclient.go; do
    expect_lanes "${path}" "${want_all%]},${tls_lane}]"
done
expect_each management-cluster/proxy.tf yes appliance kubeadm talos management-cluster-upgrade
lanes_for management-cluster/proxy.tf
compact
expect_lanes management-cluster/cluster-api.tf "${list}"
expect_each management-cluster/cluster-api.tf yes appliance+tls-inspection
expect_lanes test/e2e/tlsca/main.go "[${tls_lane}]"
expect_lanes test/e2e/ntp/main.go "[${tls_lane}]"
expect_lanes test/e2e/tlsca/main_test.go '[]'
expect_lanes test/e2e/ntp/main_test.go '[]'
for path in pkg/appliance/sitebundle.go pkg/appliance/sitefailure.go pkg/appliance/sitedefaults.go; do
    expect_lanes "${path}" "[${appliance_lane},${tls_lane}]"
done
expect_lanes pkg/appliance/sitebundle_test.go '[]'
for path in charts/kubehenge/templates/_nodesite.tpl charts/kubehenge/files/node-site.sh.tpl; do
    expect_lanes "${path}" "${want_all%]},${tls_lane}]"
done
expect_lanes test/e2e/ci/run.sh "${want_all}"

expect_lanes web/src/app.tsx "[${appliance_lane}]"
expect_lanes web/package-lock.json "[${appliance_lane}]"
expect_lanes web/src/app.test.tsx '[]'
expect_lanes web/src/a11y.test.ts '[]'
expect_lanes web/screenshots.ts '[]'
expect_lanes web/flows/fixture.ts '[]'
expect_lanes web/playwright.config.ts '[]'
expect_lanes test/unit/scope.sh '[]'
expect_lanes scripts/changelog.sh '[]'
expect_lanes scripts/subjects.sh '[]'
expect_lanes .github/workflows/subjects.yml '[]'
expect_lanes docs/changes/node-identity.md '[]'
expect_lanes test/e2e/log-allow.txt '[]'
expect_lanes test/unit/guests-trim.sh '[]'
expect_lanes test/e2e/ci/scope.sh '[]'
expect_lanes web/stylelint.config.mjs '[]'
expect_lanes pkg/ui/clusters.go "[${appliance_lane},\"k3s-machines\"]"
expect_lanes pkg/cli/serve.go "[${appliance_lane},\"k3s-machines\"]"
expect_lanes pkg/cli/cluster.go "[${appliance_lane},\"k3s-machines\"]"
expect_lanes pkg/ui/clusters_test.go '[]'
expect_lanes pkg/cli/cluster_test.go '[]'
expect_lanes pkg/appliance/testdata/tofu/main.tf "[${appliance_lane}]"
for path in pkg/cli/appliance.go pkg/cli/activity.go pkg/cli/notifications.go pkg/cli/update.go pkg/appliance/jobs.go \
    appliance/install.sh appliance/pve-entry/entry.js test/e2e/appliance.sh pkg/appliance/e2e_test.go \
    pkg/installer/run.go pkg/installer/upgrade.sh; do
    expect_lanes "${path}" "[${appliance_lane}]"
done
expect_lanes pkg/templates/e2e_test.go '["templates-talos","templates-os-a","templates-os-b"]'
expect_lanes pkg/provisioner/e2e_test.go "[${appliance_lane},\"templates-talos\",\"templates-os-a\",\"templates-os-b\"]"
for path in pkg/diagnose/diagnose.go pkg/cli/diagnose.go; do
    # shellcheck disable=SC2086 # one test per word
    expect_each "${path}" yes appliance management-cluster ${workload_tests} cluster-mesh autoscaler
    expect_each "${path}" no node-image-refresh rancher two-nodes control-plane-ha management-cluster-upgrade
done
for path in pkg/cli/etcdsnapshot.go test/e2e/cis-benchmark.sh; do
    # shellcheck disable=SC2086 # one test per word
    expect_each "${path}" yes ${workload_tests}
    expect_each "${path}" no appliance management-cluster node-image-refresh rancher two-nodes control-plane-ha
done
# shellcheck disable=SC2086 # one test per word
expect_each test/e2e/backups.sh yes ${workload_tests} cluster-mesh autoscaler
expect_each test/e2e/backups.sh no appliance node-image-refresh rancher
expect_each charts/kubehenge/templates/kubeadm.yaml yes appliance management-cluster kubeadm kubeadm-addons-a kubeadm-addons-b kubeadm-addons-c
expect_each charts/kubehenge/templates/kubeadm.yaml no rke2-etcd k3s-etcd talos node-image-refresh cluster-mesh rancher management-cluster-upgrade
expect_each charts/kubehenge/templates/rke2.yaml yes appliance management-cluster rke2-etcd rke2-machines rke2-addons-a rke2-addons-b rke2-addons-c rke2-addons-d
expect_each charts/kubehenge/templates/rke2.yaml no kubeadm k3s-etcd talos node-image-refresh cluster-mesh
expect_each charts/kubehenge/templates/talos.yaml yes appliance management-cluster talos talos-addons-a talos-addons-b talos-addons-c
expect_each charts/kubehenge/templates/talos.yaml no kubeadm rke2-etcd k3s-etcd node-image-refresh cluster-mesh
expect_each charts/kubehenge/templates/k3s.yaml yes appliance management-cluster k3s-etcd k3s-machines k3s-addons-a k3s-addons-b cluster-mesh autoscaler node-image-refresh
expect_each charts/kubehenge/templates/k3s.yaml no kubeadm rke2-etcd talos rancher two-nodes control-plane-ha management-cluster-upgrade

expect_small pkg/provisioner/cluster.go
expect_small pkg/templates/talos.go
expect_small pkg/cli/controller.go
expect_small pkg/cli/root.go
expect_small pkg/cli/csiproxy.go
expect_small pkg/csiproxy/proxy.go
expect_small charts/kubehenge/templates/_helpers.tpl
expect_small charts/kubehenge/templates/controller.yaml
expect_small charts/kubehenge/templates/autoscaler.yaml
expect_lanes charts/kubehenge/Chart.yaml '[]'
expect_lanes "charts/kubehenge/Chart.yaml${nl}docs/changelog.md" '[]'
expect_small go.mod
expect_small Makefile
expect_all .github/workflows/e2e.yml
expect_all .github/workflows/e2e-lane.yml
expect_all test/e2e/ci/run.sh
expect_small pkg/pve/storage.go
expect_small brand-new/file.txt
expect_lanes "web/src/app.tsx${nl}pkg/cli/cluster.go" "[${appliance_lane},\"k3s-machines\"]"
expect_lanes "web/src/app.tsx${nl}docs/testing.md" "[${appliance_lane}]"
expect_lanes "docs/testing.md${nl}pkg/ui/clusters.go${nl}README.md" "[${appliance_lane},\"k3s-machines\"]"
expect_lanes "test/e2e/autoscaler.sh${nl}test/e2e/node-image-refresh.sh" '["node-image-refresh","k3s-addons-b,autoscaler"]'
expect_lanes "test/e2e/rancher.sh${nl}pkg/ui/clusters.go" "[${appliance_lane},\"k3s-machines\",\"rancher\"]"
expect_each "charts/kubehenge/templates/kubeadm.yaml${nl}charts/kubehenge/templates/rke2.yaml" yes kubeadm rke2-etcd appliance
expect_each "charts/kubehenge/templates/kubeadm.yaml${nl}charts/kubehenge/templates/rke2.yaml" no talos k3s-etcd
expect_small "web/src/app.tsx${nl}pkg/provisioner/cluster.go${nl}docs/testing.md"
expect_small "docs/testing.md${nl}brand-new/file.txt"
expect_lanes 'docs/my file.md' '[]'
expect_lanes 'web/src/my page.tsx' "[${appliance_lane}]"
expect_lanes 'pkg/ui/my file.go' "[${appliance_lane},\"k3s-machines\"]"
expect_small 'weird dir/file.txt'
expect_small '"docs/caf\303\251.md"'
expect_lanes '' '[]'
expect_lanes "${nl}${nl}" '[]'
sh "${ci}/scope.sh" < /dev/null > "${work}/lanes"
read -r empty < "${work}/lanes"
if [ "${empty}" != '[]' ]; then
    echo 'FAIL: an empty diff runs a lane'
    failures=$((failures + 1))
fi
expect_each test/e2e/autoscaler.sh yes autoscaler
expect_lanes "docs/old.md${nl}docs/new.md" '[]'
expect_each "charts/kubehenge/templates/talos.yaml${nl}docs/talos.yaml" yes talos talos-addons-c
expect_each "test/e2e/rancher.sh${nl}test/e2e/rancher-new.sh" yes kubeadm
# shellcheck disable=SC2310 # its status is the answer.
if contains "${here}/../../.github/workflows/e2e.yml" 'diff --name-only --no-renames'; then :; else
    echo 'FAIL: the workflow lists the diff with renames, which names only the new path'
    failures=$((failures + 1))
fi
moved=${work}/moved
mkdir -p "${moved}/charts/kubehenge/templates" "${moved}/docs"
echo a > "${moved}/charts/kubehenge/templates/talos.yaml"
git -C "${moved}" init -q
git -C "${moved}" add .
before=$(git -C "${moved}" write-tree)
git -C "${moved}" mv charts/kubehenge/templates/talos.yaml docs/talos.yaml
after=$(git -C "${moved}" write-tree)
diffed=$(git -C "${moved}" -c core.quotepath=off diff --name-only --no-renames "${before}" "${after}" | tr -d '\r')
expect_each "${diffed}" yes talos talos-addons-a

nightly_tests=$(sh "${ci}/nightly.sh" 20000 | jq -j '.[] | split(",")[] | split("+")[0] | . + " "')
checks=$(
    printf '%s' "${all}" | jq -j '
      (if type == "array" then "" else "not-a-list " end),
      (if index("rancher") == null then "" else "rancher " end),
      (if index("appliance-upgrade") == null then "" else "appliance-upgrade " end),
      (if [.[] | select(startswith("services-") | not)] | length <= 23 then "" else "over-23 " end),
      (["appliance,management-cluster", "k3s-etcd,cluster-mesh", "k3s-addons-b,autoscaler", "talos-addons-b,services"][] as $p
        | if index($p) == null then "no-lane:\($p) " else "" end),
      (if [.[] | split(",")[]] | length == (unique | length) then "" else "twice " end),
      "|", (.[] | split(",")[] | . + " "),
      "|", (.[] | select(contains(",")) | . + " ")'
)
problems=${checks%%|*}
rest=${checks#*|}
tests_of_all=${rest%%|*}
pairs=${rest#*|}
for t in ${tests_of_all} management-cluster-upgrade rancher control-plane-ha two-nodes appliance-upgrade management-grow change-mix host-networks; do
    case " ${nightly_tests}" in
        *" ${t} "*) ;;
        *)
            printf 'FAIL: nightly.sh has no test %s\n' "${t}"
            failures=$((failures + 1))
            ;;
    esac
done
typo=${work}/typo
mkdir "${typo}"
# shellcheck disable=SC2016 # the pattern is the script's text
sed 's|need="${need} autoscaler"|need="${need} autoscalar"|' "${ci}/scope.sh" > "${typo}/scope.sh"
# shellcheck disable=SC2310 # its status is the answer.
if contains "${typo}/scope.sh" autoscalar && ! printf 'test/e2e/autoscaler.sh\n' | sh "${typo}/scope.sh" > /dev/null 2>&1; then :; else
    echo 'FAIL: scope.sh accepts a rule that names a test the nightly run lacks'
    failures=$((failures + 1))
fi

mkdir -p "${repo}/charts/kubehenge"
cp "${here}/../../charts/kubehenge/values.yaml" "${repo}/charts/kubehenge/values.yaml"
git -C "${repo}" init -q
git -C "${repo}" add charts/kubehenge/values.yaml
tree=$(git -C "${repo}" write-tree)
values=${repo}/charts/kubehenge/values.yaml
cp "${values}" "${work}/original.yaml"
scope_dir=$(cd "${ci}" && pwd)
printf 'charts/kubehenge/values.yaml\n' > "${work}/values-path"
start=${PWD}
expect_values() {
    cd "${repo}"
    sh "${scope_dir}/scope.sh" --base "${tree}" < "${work}/values-path" > "${work}/lanes"
    cd "${start}"
    read -r list < "${work}/lanes"
    case ${list} in
        *'"rancher"'*) got=yes ;;
        *) got=no ;;
    esac
    if [ "${got}" != "$2" ]; then
        printf 'FAIL: values.yaml %s: rancher in %s, want %s\n' "$1" "${list}" "$2"
        failures=$((failures + 1))
    fi
    case ${list} in
        *'"k3s-etcd,cluster-mesh"'*) ;;
        *)
            printf 'FAIL: values.yaml %s: no k3s-etcd in %s\n' "$1" "${list}"
            failures=$((failures + 1))
            ;;
    esac
}
expect_values unchanged no
sed 's|^\(    version: \)2\.[0-9.]*@|\19.9.9@|' "${work}/original.yaml" > "${values}"
expect_values 'with addons.rancher changed' yes
sed 's|turtles:v[0-9.]*@|turtles:v9.9.9@|' "${work}/original.yaml" > "${values}"
expect_values "with Rancher's Turtles changed" yes
sed 's|depName=ghcr.io/headlamp-k8s/headlamp|depName=ghcr.io/headlamp-k8s/headlamp2|; s|^  # Prometheus, Alertmanager|  # Prometheus and Alertmanager|' "${work}/original.yaml" > "${values}"
expect_values 'changed outside addons.rancher' no

for problem in ${problems}; do
    case ${problem} in
        rancher) echo 'FAIL: --all lists rancher' ;;
        appliance-upgrade) echo 'FAIL: --all lists appliance-upgrade' ;;
        over-23) printf 'FAIL: --all has over 23 lanes: %s\n' "${all}" ;;
        no-lane:*) printf 'FAIL: --all has no lane %s: %s\n' "${problem#no-lane:}" "${all}" ;;
        twice) printf 'FAIL: --all runs a test in two lanes: %s\n' "${all}" ;;
        *) printf 'FAIL: --all is not a list of lanes: %s\n' "${all}" ;;
    esac
    failures=$((failures + 1))
done
# shellcheck disable=SC2016 # expanded by the inner shell
templates_script='
. "$1/templates.sh"
node_os= from=v0 to=v0 talos_from=v0 talos_to=v0
file=$2
shift 2
# trimmed <test>: sets trimmed to the lines of the templates the test needs, with no trailing blanks.
trimmed() {
    templates_of "$1" > "${file}"
    trimmed=
    sep=
    while IFS= read -r line; do
        line=${line%"${line##*[! ]}"}
        trimmed=${trimmed}${sep}${line}
        sep="
"
    done < "${file}"
}
bad=0
for pair in "$@"; do
    trimmed "${pair%%,*}"
    first=${trimmed}
    trimmed "${pair#*,}"
    second=${trimmed}
    if [ -z "${second}" ] || [ "${second}" = "${first}" ]; then :; else
        printf "FAIL: %s: %s needs templates (%s) that %s does not make\n" "${pair}" "${pair#*,}" "${second}" "${pair%%,*}"
        bad=1
    fi
done
exit "${bad}"
'
# shellcheck disable=SC2086 # one pair per word
if ! sh -c "${templates_script}" sh "${ci}" "${work}/templates" ${pairs}; then
    failures=$((failures + 1))
fi

if [ "${failures}" -gt 0 ]; then
    printf '%s failed\n' "${failures}"
    exit 1
fi
echo 'scope: ok'
