#!/bin/sh
# Prints, as a JSON list of lanes, the end-to-end tests a pull request needs, from the paths it
# changes, one per line on standard input. A lane is a test, or two run one after the other
# on one runner, as in k3s-etcd,cluster-mesh:
#
#   git -c core.quotepath=off diff --name-only --no-renames <base> HEAD | test/e2e/ci/scope.sh [--base <base>]
#   test/e2e/ci/scope.sh --all
#
# A path no rule below names needs a small set, one lane per distribution and the appliance's, which
# the nightly run and --all widen to every lane. Only a pull request that is ready runs
# end-to-end tests, so a rule that leaves a test out lets a change reach main
# without it until the nightly run, which runs them all: leave a test out only for a path it cannot
# reach. The nightly run's own tests are long, so a pull request runs one only for its own script
# and the code only it exercises.
# With --base, run in the repository's checkout, a change to the chart's values brings Rancher's
# test only when it changes addons.rancher since <base>, a commit or tree; without it, any change to
# them does.
set -eu

base=
if [ "${1:-}" = --base ]; then
    base=${2:?usage: $0 [--base <commit>] | --all}
    shift 2
fi
# rancher_block <values.yaml>: the values' addons.rancher block, from its key to the next key or
# comment at its depth.
rancher_block() {
    awk '{ sub(/\r$/, "") } /^addons:/ { a = 1; next } /^[^ #]/ { a = 0 } a && /^  rancher:/ { r = 1; print; next }
        r && /^  [^ ]/ { r = 0 } r { print }'
}
# rancher_changed: whether addons.rancher differs between <base> and the checkout.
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
# The templates test, split by family so that no lane of it runs long (run.sh). It ran in the
# management-cluster test, so each change that brings that test brings these.
templates='templates-talos templates-os-a templates-os-b'
# A lane starts when the lanes before it in this list have, and a run runs a limited number at once,
# so the longest lanes come first, as one run measured them.
all="appliance management-cluster node-image-refresh k3s-etcd cluster-mesh k3s-addons-b autoscaler"
all="${all} kubeadm-addons-a talos-addons-a rke2-machines rke2-addons-c kubeadm talos-addons-c k3s-machines"
all="${all} rke2-etcd rke2-addons-a talos rke2-addons-d talos-addons-b kubeadm-addons-b k3s-addons-a"
all="${all} rke2-addons-b kubeadm-addons-c ${templates}"
# The tests that make a cluster of kubehenge-k3s themselves, beside the workload tests of k3s. The
# nightly run's own four do too, and join a pull request only for their own code.
k3s_users='cluster-mesh node-image-refresh autoscaler'
# The tests that run `kubehenge serve`: the appliance's service, and the one workload test that
# replaces machines in a namespace the interface creates in (workload-cluster.sh, creator_config),
# where `kubehenge cluster` acts through it.
interface_users='appliance k3s-machines'
# The tests that install the chart and look for its ClusterClasses (lib.sh, appliance.sh).
chart_users='management-cluster appliance'
# What a path no rule names runs: the lifecycle lane of each distribution and the appliance.
representative='appliance kubeadm rke2-machines k3s-machines talos'
# Tests the nightly run adds to --all. tls-inspection is the appliance's test behind TLS inspection,
# for the code that handles a proxy or a Site CA: one lane more than --all's, which waits for a runner
# behind the others. The nightly run adds its workload half (nightly.sh).
nightly='management-cluster-upgrade rancher control-plane-ha two-nodes appliance-upgrade management-grow tls-inspection offline-templates change-mix host-networks'
tls_lane='appliance+tls-inspection'
# Tests that share a lane, one after the other on its runner, which keeps a pull request at 23 lanes. Each pair ends within the longest lane, and the first test leaves
# no guest behind (docs/testing.md).
pairs='appliance,management-cluster k3s-etcd,cluster-mesh k3s-addons-b,autoscaler'
# lane_of <test>: sets lane to the lane the test runs in, its pair or itself. It sets a variable
# because a command substitution starts a process for each test.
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
        # Documentation, the other workflows and the checks' own settings run no end-to-end test; nor
        # do unit tests, nor the nightly run's own list.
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
        # The web interface's unit and flow tests, its lint settings and the script that takes the docs' screenshots.
        web/*.test.ts | web/*.test.tsx | web/screenshots.ts | web/stylelint.config.mjs) ;;
        web/flows/* | web/playwright.config.ts) ;;
        # The Go tests that run against a Proxmox VE host are the tests' own, as `make e2e-*` runs them.
        pkg/appliance/e2e_test.go) need="${need} appliance" ;;
        pkg/templates/e2e_test.go) need="${need} ${templates}" ;;
        *e2e_test.go) need="${need} management-cluster" ;;
        # They hold the Rancher and Turtles pins to what Rancher's test proved.
        pkg/provisioner/rancher*_test.go | pkg/provisioner/turtles*_test.go | charts/kubehenge/rancher_test.go)
            need="${need} rancher"
            ;;
        *_test.go) ;;
        # What reads the proxy and the Site CA, which the lane behind TLS inspection runs alone.
        test/e2e/ci/egress.sh | test/e2e/tlsca/* | test/e2e/ntp/*) need="${need} tls-inspection" ;;
        pkg/appliance/proxy.go | pkg/appliance/sitebundle.go | pkg/appliance/sitefailure.go | pkg/appliance/sitedefaults.go)
            need="${need} appliance tls-inspection"
            ;;
        pkg/ui/sitecaroll.go) need="${need} ${interface_users} tls-inspection" ;;
        pkg/provisioner/egress.go | pkg/provisioner/siteca*.go | pkg/templates/proxy.go | pkg/templates/sitecache.go | pkg/cli/proxyclient.go | pkg/cli/template.go | \
            charts/kubehenge/templates/_nodesite.tpl | charts/kubehenge/files/node-site.sh.tpl)
            need="${need} ${all} tls-inspection"
            ;;
        # cluster-api.tf patches the Site CA into the Add-on Provider for Helm.
        management-cluster/proxy.tf | management-cluster/charts/proxy/* | management-cluster/cluster-api.tf) need="${need} ${all} management-cluster-upgrade tls-inspection" ;;
        # The interface, the appliance's commands and what installs the appliance. The interface is
        # also what `kubehenge cluster` reaches, in the one workload test that runs it.
        pkg/ui/* | pkg/cli/serve.go | pkg/cli/cluster.go) need="${need} ${interface_users}" ;;
        # Only the appliance's service and installer run the built web pages, and only the appliance's
        # test runs the installer.
        appliance/* | pkg/appliance/* | pkg/installer/* | web/* | test/e2e/appliance.sh | test/e2e/appliance-care.sh) need="${need} appliance" ;;
        pkg/cli/appliance.go | pkg/cli/activity.go | pkg/cli/notifications.go | pkg/cli/update.go) need="${need} appliance" ;;
        */testdata/* | test/integration/*) ;;
        # The support bundle is made by every workload test, and by the interface for a cluster.
        pkg/diagnose/* | pkg/cli/diagnose.go) need="${need} appliance ${workload}" ;;
        # `etcd-snapshot decrypt` reads back the snapshots the workload tests take.
        pkg/cli/etcdsnapshot.go | test/e2e/cis-benchmark.sh) need="${need} ${workload}" ;;
        # A distribution's ClusterClass is used by the tests that make a cluster of it, and read by
        # the tests that install the chart. The helpers every class includes are in _helpers.tpl.
        charts/kubehenge/templates/kubeadm.yaml) need="${need} ${chart_users} ${kubeadm}" ;;
        charts/kubehenge/templates/rke2.yaml) need="${need} ${chart_users} ${rke2}" ;;
        charts/kubehenge/templates/k3s.yaml) need="${need} ${chart_users} ${k3s} ${k3s_users}" ;;
        charts/kubehenge/templates/talos.yaml) need="${need} ${chart_users} ${talos}" ;;
        # Only `make unit` runs the unit tests, and only this script and the nightly list choose lanes.
        test/e2e/ci/nightly.sh | test/e2e/ci/scope.sh | test/unit/*) ;;
        # Nightly only: the draw takes a different distribution each night.
        test/e2e/change-mix.sh | test/e2e/change-mix-allow.txt | test/e2e/ci/change-mix-draw.sh) ;;
        # The log scan judges only the nightly run, and `make rescan` judges a changed list on saved logs.
        test/e2e/log-allow.txt) ;;
        test/e2e/ci/offline.sh) need="${need} offline-templates" ;;
        test/e2e/host-networks.sh) need="${need} host-networks" ;;
        test/e2e/management-cluster-upgrade.sh) need="${need} management-cluster-upgrade" ;;
        # The providers held back, which the upgrade test starts on, as does each distribution's lifecycle lane.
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
        test/e2e/management-cluster.sh | test/e2e/lib.sh) need="${need} management-cluster management-cluster-upgrade" ;;
        # What every lane runs.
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
        # A release is a tag on a commit whose nightly run passed (release-build.yml), so a version bump runs no lane.
        charts/kubehenge/Chart.yaml) ;;
        charts/kubehenge/files/kube-vip-credentials.sh) need="${need} ${all} control-plane-ha" ;;
        *) need="${need} ${representative}" ;;
    esac
done

case " ${need} " in
    *" management-cluster "*) need="${need} ${templates}" ;;
    *) ;;
esac

# A rule that names a test the nightly run does not have would leave a lane out for good.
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
