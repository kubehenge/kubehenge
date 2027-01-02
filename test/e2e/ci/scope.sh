#!/bin/sh
set -eu

base=
if [ "${1:-}" = --base ]; then
    base=${2:?usage: $0 [--base <commit>] | --all}
    shift 2
fi
rancher_block() {
    awk '{ sub(/\r$/, "") } /^addons:/ { a = 1; next } /^[^ #]/ { a = 0 } a && /^  rancher:/ { r = 1; print; next }
        r && /^  [^ ]/ { r = 0 } r { print }'
}
rancher_changed() {
    [ -n "${base}" ] || return 0
    root=$(git rev-parse --show-toplevel)
    before=$(git show "${base}:charts/kubehenge/values.yaml") || return 0
    before=$(printf '%s\n' "${before}" | rancher_block)
    after=$(rancher_block < "${root}/charts/kubehenge/values.yaml")
    [ "${before}" != "${after}" ]
}

kubeadm='kubeadm kubeadm-addons-a kubeadm-addons-b kubeadm-addons-c'
rke2='rke2-etcd rke2-machines rke2-addons-a rke2-addons-b rke2-addons-c rke2-addons-d'
k3s='k3s-etcd k3s-machines k3s-addons-a k3s-addons-b'
talos='talos talos-addons-a talos-addons-b talos-addons-c'
workload="${kubeadm} ${rke2} ${k3s} ${talos}"
templates='templates-talos templates-os-a templates-os-b'
pieces=
for script in "$(dirname "$0")"/../services-*.sh; do
    piece=${script##*/}
    piece=${piece%.sh}
    case ${piece} in
        services-common | 'services-*') ;;
        *) pieces="${pieces} ${piece}" ;;
    esac
done
services="services${pieces}"
all="appliance management-cluster node-image-refresh k3s-etcd cluster-mesh k3s-addons-b autoscaler services"
all="${all} kubeadm-addons-a talos-addons-a rke2-machines rke2-addons-c kubeadm talos-addons-c k3s-machines"
all="${all} rke2-etcd rke2-addons-a talos rke2-addons-d talos-addons-b kubeadm-addons-b k3s-addons-a"
all="${all} rke2-addons-b kubeadm-addons-c ${templates}${pieces}"
k3s_users='cluster-mesh node-image-refresh autoscaler'
interface_users='appliance k3s-machines'
chart_users='management-cluster appliance'
representative='appliance kubeadm rke2-machines k3s-machines talos'
nightly='management-cluster-upgrade rancher control-plane-ha two-nodes appliance-upgrade management-grow tls-inspection offline-templates change-mix host-networks'
tls_lane='appliance+tls-inspection'
pairs='appliance,management-cluster k3s-etcd,cluster-mesh k3s-addons-b,autoscaler talos-addons-b,services'
lane_of() {
    lane=$1
    if [ "$1" = tls-inspection ]; then
        lane=${tls_lane}
        return
    fi
    for lane_pair in ${pairs}; do
        case ",${lane_pair}," in
            *",$1,"*)
                lane=${lane_pair}
                return
                ;;
            *) ;;
        esac
    done
}
need=
[ "${1:-}" != --all ] || need=${all}
[ -n "${need}" ] || while IFS= read -r path; do
    case "${path}" in
        '') ;;
        *.md | docs/* | website/* | LICENSE | .gitignore | .gitattributes | renovate.json | .yamllint.yaml) ;;
        .golangci.yml | .markdownlint* | .github/ISSUE_TEMPLATE/* | .github/workflows/ci.yml) ;;
        .github/workflows/codeql.yml | .github/workflows/scorecard.yml | .github/workflows/release.yml) ;;
        .github/workflows/release-build.yml | .github/workflows/fuzz.yml | scripts/sbom.sh | scripts/syft.yaml | scripts/changelog.sh) ;;
        scripts/subjects.sh | .github/workflows/subjects.yml) ;;
        .github/codeql-config.yml | .github/zizmor.yml) ;;
        .github/workflows/website.yml | osv-scanner.toml | scripts/lint/*) ;;
        .github/workflows/cache.yml | scripts/cache-prune.sh) ;;
        .github/workflows/links.yml | .github/actionlint.yaml | .github/dependency-review-config.yml) ;;
        .typos.toml | lychee.toml) ;;
        web/*.test.ts | web/*.test.tsx | web/screenshots.ts | web/stylelint.config.mjs) ;;
        web/flows/* | web/playwright.config.ts) ;;
        pkg/appliance/e2e_test.go) need="${need} appliance" ;;
        pkg/templates/e2e_test.go) need="${need} ${templates}" ;;
        *e2e_test.go) need="${need} management-cluster" ;;
        pkg/provisioner/rancher*_test.go | pkg/provisioner/turtles*_test.go | charts/kubehenge/rancher_test.go)
            need="${need} rancher"
            ;;
        *_test.go) ;;
        test/e2e/ci/egress.sh | test/e2e/tlsca/* | test/e2e/ntp/*) need="${need} tls-inspection" ;;
        pkg/appliance/proxy.go | pkg/appliance/sitebundle.go | pkg/appliance/sitefailure.go | pkg/appliance/sitedefaults.go)
            need="${need} appliance tls-inspection"
            ;;
        pkg/ui/sitecaroll.go) need="${need} ${interface_users} tls-inspection" ;;
        pkg/provisioner/egress.go | pkg/provisioner/siteca*.go | pkg/templates/proxy.go | pkg/templates/sitecache.go | pkg/cli/proxyclient.go | pkg/cli/template.go | \
            charts/kubehenge/templates/_nodesite.tpl | charts/kubehenge/files/node-site.sh.tpl)
            need="${need} ${all} tls-inspection"
            ;;
        management-cluster/proxy.tf | management-cluster/charts/proxy/* | management-cluster/cluster-api.tf) need="${need} ${all} management-cluster-upgrade tls-inspection" ;;
        pkg/ui/* | pkg/cli/serve.go | pkg/cli/cluster.go) need="${need} ${interface_users}" ;;
        appliance/* | pkg/appliance/* | pkg/installer/* | web/* | test/e2e/appliance.sh | test/e2e/appliance-care.sh) need="${need} appliance" ;;
        pkg/cli/appliance.go | pkg/cli/activity.go | pkg/cli/notifications.go | pkg/cli/update.go) need="${need} appliance" ;;
        */testdata/* | test/integration/*) ;;
        pkg/diagnose/* | pkg/cli/diagnose.go) need="${need} appliance ${workload}" ;;
        pkg/cli/etcdsnapshot.go | test/e2e/cis-benchmark.sh) need="${need} ${workload}" ;;
        charts/kubehenge/templates/kubeadm.yaml) need="${need} ${chart_users} ${kubeadm}" ;;
        charts/kubehenge/templates/rke2.yaml) need="${need} ${chart_users} ${rke2}" ;;
        charts/kubehenge/templates/k3s.yaml) need="${need} ${chart_users} ${k3s} ${k3s_users}" ;;
        charts/kubehenge/templates/talos.yaml) need="${need} ${chart_users} ${talos} ${services}" ;;
        test/e2e/ci/nightly.sh | test/e2e/ci/scope.sh | test/unit/*) ;;
        test/e2e/change-mix.sh | test/e2e/change-mix-allow.txt | test/e2e/ci/change-mix-draw.sh) ;;
        test/e2e/log-allow.txt) ;;
        test/e2e/ci/offline.sh) need="${need} offline-templates" ;;
        test/e2e/host-networks.sh) need="${need} host-networks" ;;
        test/e2e/management-cluster-upgrade.sh) need="${need} management-cluster-upgrade" ;;
        test/e2e/providers-behind.sh) need="${need} management-cluster-upgrade rke2-machines k3s-machines kubeadm talos" ;;
        test/e2e/appliance-upgrade.sh | test/e2e/assistant-checks.sh) need="${need} appliance-upgrade" ;;
        test/e2e/interface-checks.sh | test/e2e/log-scan.sh) need="${need} appliance appliance-upgrade ${workload}" ;;
        test/e2e/command-cluster.sh) need="${need} k3s-machines" ;;
        test/e2e/management-grow.sh) need="${need} management-grow" ;;
        test/e2e/rancher.sh) need="${need} rancher" ;;
        test/e2e/control-plane-ha.sh) need="${need} control-plane-ha" ;;
        test/e2e/two-nodes.sh | test/e2e/ci/second-node.sh | test/e2e/ci/lxcfs.sh) need="${need} two-nodes" ;;
        test/e2e/workload-cluster.sh | test/e2e/command-backups.sh) need="${need} ${workload}" ;;
        test/e2e/backups.sh) need="${need} ${workload} cluster-mesh" ;;
        test/e2e/cluster-mesh.sh) need="${need} cluster-mesh" ;;
        test/e2e/node-image-refresh.sh) need="${need} node-image-refresh" ;;
        test/e2e/autoscaler.sh) need="${need} autoscaler" ;;
        test/e2e/services.sh) need="${need} services" ;;
        test/e2e/services-common.sh) need="${need} ${services}" ;;
        test/e2e/services-*.sh)
            [ ! -e "$(dirname "$0")/../${path##*/}" ] || need="${need} $(basename "${path}" .sh)"
            ;;
        test/e2e/management-cluster.sh | test/e2e/lib.sh) need="${need} management-cluster management-cluster-upgrade" ;;
        .github/workflows/e2e.yml | .github/workflows/e2e-lane.yml | .github/workflows/e2e-try.yml | test/e2e/ci/run.sh) need="${need} ${all}" ;;
        management-cluster/* | pkg/provisioner/operator.go | pkg/cli/wait.go | scripts/provider-image.sh | scripts/*-patches/*)
            need="${need} ${all} management-cluster-upgrade"
            ;;
        charts/kubehenge/values.yaml)
            need="${need} ${all}"
            # shellcheck disable=SC2310 # its answer is the condition.
            if rancher_changed; then need="${need} rancher"; fi
            ;;
        pkg/provisioner/rancher*.go | pkg/provisioner/turtles*.go | pkg/provisioner/hooks.go | pkg/provisioner/upgradehold.go) need="${need} ${all} rancher" ;;
        pkg/provisioner/placement.go | pkg/provisioner/ha*.go | pkg/provisioner/addons.go | pkg/provisioner/snapshots.go) need="${need} ${all} two-nodes" ;;
        pkg/pve/failover.go | pkg/cli/pveproxy.go) need="${need} ${all} two-nodes" ;;
        charts/kubehenge/Chart.yaml) ;;
        charts/kubehenge/files/kube-vip-credentials.sh) need="${need} ${all} control-plane-ha" ;;
        *) need="${need} ${representative}" ;;
    esac
done

case " ${need} " in
    *" management-cluster "*) need="${need} ${templates}" ;;
    *) ;;
esac

for t in ${need}; do
    case " ${all} ${nightly} " in
        *" ${t} "*) ;;
        *)
            echo "scope.sh: unknown test ${t}" >&2
            exit 1
            ;;
    esac
done

printf '['
sep=
printed=' '
for t in ${all} ${nightly}; do
    case " ${need} " in
        *" ${t} "*) ;;
        *) continue ;;
    esac
    lane_of "${t}"
    case "${printed}" in
        *" ${lane} "*) ;;
        *)
            printf '%s"%s"' "${sep}" "${lane}"
            sep=', '
            printed="${printed}${lane} "
            ;;
    esac
done
printf ']\n'
