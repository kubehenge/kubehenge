#!/bin/sh
# shellcheck disable=SC2154 # distribution, cni, ns, name and work are workload-cluster.sh's, which sources this.
# The CIS Kubernetes Benchmark for a workload cluster hardened with the cis variable, sourced by
# workload-cluster.sh, whose wl, work, distribution, cni, ns, name, on_machines and fail it uses.
#
# kube-bench checks a control-plane node against the benchmark's control-plane, etcd and node
# sections, and a worker against its node section, and every check that fails fails the test,
# unless it is one of the exceptions below. The policies section is left out: it judges what runs
# in the cluster, which is its users', not how Kubehenge builds it. kubeadm is checked against the
# CIS benchmark itself, RKE2 and k3s against their own, as Rancher's security-scan carries them.

# kube-bench's latest release predates the benchmark's 2.0, so it runs with the 2.0 configuration
# from its main branch at this commit, each file checked against its SHA-256. security-scan carries kube-bench and the RKE2 and k3s
# benchmarks together.
# renovate: datasource=docker depName=docker.io/aquasec/kube-bench
kube_bench_image=docker.io/aquasec/kube-bench:v0.17.0@sha256:6ec44f70a156bc2b622a421c6848b280bfd514fd28ae198d8e78ea1c943984ea
kube_bench_commit=e278a5915a982f2756026de6e2f9ca77077ef9f9
kube_bench_sums='f274224ff57a5aa945fffa673224ac1830f0b10ed1c015fa04810c1f85e15374  config.yaml
f8beefa9c5392e5c25d03e802294ad1852ac094d3bf3053903dad718f599e3b7  cis-2.0/config.yaml
0b1b74801b86638646a9bfb83c1f1f861c96f0f9009a96f4dc966889cad48b8d  cis-2.0/master.yaml
6e1ed27051bffcebbaeba5e6895c81704efd785e9daf8bb896febe8f135862a7  cis-2.0/node.yaml
c675e598ab6414b2e2e1b4e8dc9d947dd2d3fd3138ad1107b07c83cfb4c96897  cis-2.0/controlplane.yaml
6febdc4959f769153ffe3b605a8b4db794b29ed605e11cbe651575d0f7d768a5  cis-2.0/etcd.yaml
716ac411115288c01553491b6fe96d85366c3d012af8bdc2abda9ae7d10884f9  cis-2.0/policies.yaml'
# renovate: datasource=docker depName=docker.io/rancher/security-scan
security_scan_image=docker.io/rancher/security-scan:v0.11.0@sha256:b412acac0499cddcb0934c4cae184d6e4065c3b2b0dfa5b3074d846d37bcbaff

# cis_exceptions: the checks the cluster fails by design, each with why, as a JSON list.
cis_exceptions() {
    case ${distribution}+${cni} in
        # 1.1.12: kubeadm runs etcd as root, so its data belongs to root, not to an etcd user.
        # Kubernetes has no supported way to run kubeadm's etcd as another user.
        kubeadm+*) echo '["1.1.12"]' ;;
        # 1.1.9 and 1.1.10: k3s's benchmark looks for CNI files only in /var/lib/cni/networks, where
        # flannel's host-local IPAM keeps its leases. Cilium and Calico allocate addresses through
        # their own IPAM and write nothing there, and kube-bench fails a check that finds no file.
        # cis_cni_files checks the files they do write in its place.
        k3s+cilium | k3s+calico) echo '["1.1.9", "1.1.10"]' ;;
        *) echo '[]' ;;
    esac
}

# cis_cni_files: CIS 1.1.9 and 1.1.10 on every node, over the files the CNI writes: Cilium's
# 05-cilium.conflist, Calico's 10-calico.conflist and calico-kubeconfig in /etc/cni/net.d, and any
# address leases in /var/lib/cni/networks. Each is 600 or tighter and owned by root:root.
cis_cni_files() {
    for machine in $(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name}" -o jsonpath='{.items[*].metadata.name}'); do
        # shellcheck disable=SC2016 # expanded on the node.
        found=$(on_machines "${machine}" 'for d in /etc/cni/net.d /var/lib/cni/networks; do [ ! -d "$d" ] || find "$d" -type f ! -name lock -exec stat -c "%a %U:%G %n" {} +; done') ||
            fail "cannot list the CNI files on ${machine}"
        printf '%s CNI files:\n%s\n' "${machine}" "${found}"
        [ -n "${found}" ] || fail "${machine} has no CNI file in /etc/cni/net.d"
        loose=$(printf '%s\n' "${found}" | awk '$1 !~ /^[0246]00$/ || $2 != "root:root"')
        [ -z "${loose}" ] || fail "CIS 1.1.9 and 1.1.10: CNI files on ${machine} not 600 or tighter and owned by root:root:
${loose}"
    done
}

# cis_job <name> <control plane: true|false> <targets>: a kube-bench Job on a node of that kind,
# reading the host's configuration through read-only mounts and its processes through its PID
# namespace.
cis_job() {
    # Only what the node has: a missing path would be made on the host, or fail the pod. /var/lib
    # holds the kubelet's, etcd's, RKE2's and k3s's data and the CNI's address leases; Rancher's
    # benchmarks read k3s's components' arguments from the journal.
    host_paths="/var/lib /var/log/journal /run/log/journal /etc/systemd /lib/systemd"
    case ${distribution} in
        kubeadm)
            image=${kube_bench_image} config=/opt/kube-bench/cfg benchmark=cis-2.0
            host_paths="${host_paths} /etc/kubernetes /etc/cni/net.d /opt/cni/bin"
            ;;
        rke2)
            image=${security_scan_image} config=/etc/kube-bench/cfg benchmark=rke2-cis-2.0
            host_paths="${host_paths} /etc/rancher /etc/cni/net.d"
            ;;
        *)
            image=${security_scan_image} config=/etc/kube-bench/cfg benchmark=${distribution}-cis-2.0
            host_paths="${host_paths} /etc/rancher"
            ;;
    esac
    operator=DoesNotExist
    [ "$2" = true ] && operator=Exists
    mounts='' volumes='' index=0
    for path in ${host_paths}; do
        mounts="${mounts}$(printf '\n            - {name: host-%s, mountPath: %s, readOnly: true}' "${index}" "${path}")"
        volumes="${volumes}$(printf '\n        - {name: host-%s, hostPath: {path: %s, type: Directory}}' "${index}" "${path}")"
        index=$((index + 1))
    done
    mounts="${mounts}$(printf '\n            - {name: host-bin, mountPath: /usr/local/mount-from-host/bin, readOnly: true}')"
    volumes="${volumes}$(printf '\n        - {name: host-bin, hostPath: {path: /usr/bin, type: Directory}}')"
    if [ "${distribution}" = kubeadm ]; then
        mounts="${mounts}$(printf '\n            - {name: config, mountPath: %s, readOnly: true}\n            - {name: benchmark, mountPath: %s/cis-2.0, readOnly: true}' "${config}" "${config}")"
        volumes="${volumes}$(printf '\n        - {name: config, configMap: {name: kube-bench-config}}\n        - {name: benchmark, configMap: {name: kube-bench-cis-2.0}}')"
    fi
    cat << EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $1
  namespace: e2e-cis
spec:
  backoffLimit: 0
  template:
    spec:
      hostPID: true
      # SELinux keeps a confined container out of the host's configuration and data, whatever it mounts.
      securityContext: {seLinuxOptions: {type: spc_t, level: s0}}
      restartPolicy: Never
      tolerations: [{operator: Exists}]
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: ${operator}}]
      containers:
        - name: kube-bench
          image: ${image}
          command: [kube-bench, run, --benchmark, ${benchmark}, --targets, "$3", --config-dir, ${config}, --json, --noremediations]
          resources:
            requests: {cpu: 10m, memory: 64Mi}
            limits: {memory: 512Mi}
          volumeMounts:${mounts}
      volumes:${volumes}
EOF
}

# cis_job_done <job>: whether the Job completed. A Job that failed ends the lane at once, with its
# pods' status and events, instead of leaving the wait to run out.
cis_job_done() {
    wl -n e2e-cis get "job/$1" -o json |
        jq -e 'any(.status.conditions[]?; .type == "Complete" and .status == "True")' > /dev/null && return 0
    if wl -n e2e-cis get "job/$1" -o json |
        jq -e 'any(.status.conditions[]?; .type == "Failed" and .status == "True")' > /dev/null; then
        wl -n e2e-cis get pods -l "job-name=$1" -o wide >&2 || true
        wl -n e2e-cis describe pods -l "job-name=$1" >&2 || true
        wl -n e2e-cis get events --sort-by=.lastTimestamp >&2 || true
        fail "kube-bench's job $1 failed"
    fi
    return 1
}

cis_benchmark() {
    new_namespace wl e2e-cis
    # kube-bench reads the host's processes and files, which only Pod Security's privileged level allows.
    wl label namespace e2e-cis pod-security.kubernetes.io/enforce=privileged
    if [ "${distribution}" = kubeadm ]; then
        raw=https://raw.githubusercontent.com/aquasecurity/kube-bench/${kube_bench_commit}/cfg
        mkdir -p "${work}/kube-bench/cis-2.0"
        curl -sSfL --retry 8 --retry-all-errors -o "${work}/kube-bench/config.yaml" "${raw}/config.yaml"
        for f in config master node controlplane etcd policies; do
            curl -sSfL --retry 8 --retry-all-errors -o "${work}/kube-bench/cis-2.0/${f}.yaml" "${raw}/cis-2.0/${f}.yaml"
        done
        (cd "${work}/kube-bench" && echo "${kube_bench_sums}" | sha256sum --check --strict --quiet -)
        wl -n e2e-cis create configmap kube-bench-config --from-file="${work}/kube-bench/config.yaml"
        wl -n e2e-cis create configmap kube-bench-cis-2.0 --from-file="${work}/kube-bench/cis-2.0"
    fi
    cis_job cis-control-plane true master,controlplane,etcd,node > "${work}/cis-control-plane.yaml"
    cis_job cis-worker false node > "${work}/cis-worker.yaml"
    wl apply -f "${work}/cis-control-plane.yaml" -f "${work}/cis-worker.yaml"
    exceptions=$(cis_exceptions)
    for job in cis-control-plane cis-worker; do
        until_true 600 "kube-bench's ${job} job complete" cis_job_done "${job}"
        # kube-bench writes its report as one JSON line, its own log lines beside it.
        wl -n e2e-cis logs "job/${job}" | grep '^{' > "${work}/${job}.json" ||
            fail "kube-bench reported nothing on the ${job#cis-}"
        jq -r '.Controls[] | "\(.text): \(.total_pass) passed, \(.total_fail) failed, \(.total_warn) to check by hand"' "${work}/${job}.json"
        failed=$(jq -r --argjson except "${exceptions}" \
            '[.Controls[].tests[].results[] | select(.status == "FAIL" and (.test_number | IN($except[]) | not)) | "\(.test_number) \(.test_desc), audit found: \(.actual_value // "" | if . == "" then "nothing" else . end)"] | .[]' \
            "${work}/${job}.json")
        [ -z "${failed}" ] || fail "the ${job#cis-} fails the CIS benchmark:
${failed}"
    done
    case ${distribution}+${cni} in
        k3s+cilium | k3s+calico) cis_cni_files ;;
        *) ;;
    esac
    wl delete namespace e2e-cis --wait --timeout=5m
}
