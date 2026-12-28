#!/bin/sh
# Unit test of test/e2e/ci/outage.sh, which tells a test that an outside outage ended, a registry
# or a download host answering 5xx, from one that failed on its own: only the last "Error:" block of
# the log, an image pull that timed out and Talos's etcd left Failed on a pull count.
#
#   test/unit/outage.sh
set -eu

here=$(dirname "$0")
outage=${here}/../e2e/ci/outage.sh

passes=0 failures=0
ok() { passes=$((passes + 1)); }
bad() {
    printf 'FAIL: %s\n' "$1"
    failures=$((failures + 1))
}

log=$(mktemp)
trap 'rm -f "${log}"' EXIT

# check <what> <outage|test> <log text>: whether outage.sh reads the log as ended by an outage.
check() {
    printf '%s\n' "$3" > "${log}"
    code=0
    sh "${outage}" "${log}" > /dev/null || code=$?
    case $2-${code} in
        outage-0 | test-1) ok ;;
        outage-*) bad "$1: not read as an outage" ;;
        *) bad "$1: read as an outage" ;;
    esac
}

# The lane of the kubeadm test as it ended on 503 from ghcr.io, with the diagnostics that followed.
chart='Plan: 0 to add, 1 to change, 0 to destroy.

Error: Error locating chart

  with module.management_cluster.helm_release.proxmox_csi,
  on .terraform/modules/management_cluster/management-cluster/storage.tf line 223, in resource "helm_release" "proxmox_csi":
 223: resource "helm_release" "proxmox_csi" {

Unable to locate chart
oci://ghcr.io/sergelogvinov/charts/proxmox-csi-plugin@sha256:bbd954924333b2c6dd0a01ed6b347f0798c4ed9f2de99b0c3d0bcef3e9f9efdd:
failed to perform "FetchReference" on source: GET
"https://ghcr.io/v2/sergelogvinov/charts/proxmox-csi-plugin/manifests/sha256:bbd954924333b2c6dd0a01ed6b347f0798c4ed9f2de99b0c3d0bcef3e9f9efdd":
GET
"https://ghcr.io/token?scope=repository%3Asergelogvinov%2Fcharts%2Fproxmox-csi-plugin%3Apull&service=ghcr.io":
response status code 503: unavailable: service unavailable

cilium:
command terminated with exit code 124
error: error from server (NotFound): namespaces "headlamp" not found in namespace "headlamp"
make: *** [Makefile:513: e2e-workload-cluster] Error 1'
check "a chart fetch answered 503 by the registry" outage "${chart}"

printf '%s\n' "${chart}" > "${log}"
got=$(sh "${outage}" "${log}")
if [ "${got}" = 'response status code 503: unavailable: service unavailable' ]; then ok; else bad "the status line: ${got}"; fi

check "a release download answered 502 by GitHub" outage 'Error: download failed
GET "https://github.com/siderolabs/talos/releases/download/v1/talosctl-linux-amd64": 502 Bad Gateway'
check "an image pull answered 503 by quay.io" outage 'Error: pulling image
GET https://quay.io/v2/x/manifests/latest: unexpected status code 503 Service Unavailable'

check "a chart fetch whose download host broke the TLS connection" outage 'Error: Error locating chart
Unable to locate chart
oci://quay.io/jetstack/charts/cert-manager@sha256:dbc23aaa:
failed to perform "Fetch" on source: Get
"https://cdn01.quay.io/quayio-production-s3/sha256/a3/a37cabcc":
remote error: tls: internal error'

check "an image pull that timed out reaching Docker Hub" outage 'Warning  Failed  pod/istiod-1  Failed to pull image "docker.io/istio/pilot:1.32.0": Head "https://registry-1.docker.io/v2/istio/pilot/manifests/1.32.0": dial tcp 98.86.33.17:443: i/o timeout
FAIL: timed out: istiod available'
check "an image pull of an image that does not exist" test 'Warning  Failed  pod/istiod-1  Failed to pull image "docker.io/istio/nope:1": rpc error: manifest unknown: not found
FAIL: timed out: istiod available'

check "an assertion" test 'Error: expected the node to be Ready, got NotReady
make: *** [Makefile:513: e2e-workload-cluster] Error 1'
check "a timeout of our own wait" test 'Error: timed out after 1800s waiting for ghcr.io/x to be pulled by the kubelet'
check "a 5xx from a host of our own" test 'Error: GET https://pve.example.test:8006/api2/json: response status code 503'
check "a 404 from a registry" test 'Error: GET https://ghcr.io/v2/x/manifests/y: response status code 404: not found'
check "no error block" test 'all steps passed'
check "an earlier outage, a later test failure" test "${chart}
Error: expected 3 replicas, got 2"
check "an outage the test went on from, only a lowercase error after" outage "${chart}
error: error from server (NotFound): namespaces \"headlamp\" not found"

# etcd as a lane applying the module left it, in OpenTofu's warning.
etcd='Warning: failed checks

etcd to be healthy: 1 error occurred:
	* 172.20.99.11: service "etcd" not in expected state "Running": current
state [Failed] Failed to run pre stage: failed to pull image
"registry.k8s.io/etcd:v3.7.4": 1 error(s) occurred:
	image verification failed: no valid signature found: bundle tag not found'
check "etcd's signature lookup answered 429" outage "${etcd}
failed to resolve .sig tag
unexpected status from HEAD request to
https://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/etcd/manifests/sha256-47d2.sig:
429 Too Many Requests



Error: error waiting for cluster health

context deadline exceeded"
check "etcd's image refused for its signature" test "${etcd}



Error: error waiting for cluster health

context deadline exceeded"

check "a failure of its own after an apply that went on from etcd's 429" test "${etcd}
429 Too Many Requests

Apply complete! Resources: 12 added, 0 changed, 0 destroyed.
FAIL: the cluster lost its data"

rm -f "${log}"
code=0
sh "${outage}" "${log}" > /dev/null || code=$?
if [ "${code}" -eq 1 ]; then ok; else bad "a missing log: status ${code}"; fi

printf '%d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]
