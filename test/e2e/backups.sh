#!/bin/sh
# shellcheck disable=SC2154 # ns and work are the sourcing test's.

s3_pid=

s3_store() {
    target=$(printf '%s' "$1" | jq -c --arg t "${KUBEHENGE_E2E_BACKUP_TARGET}" \
        '.metadata.annotations["kubehenge.dev/backup-targets"] // "[]" | fromjson | .[] | select(.name == $t)')
    [ -n "${target}" ] || fail "the class offers no backup target ${KUBEHENGE_E2E_BACKUP_TARGET}"
    s3_endpoint=$(printf '%s' "${target}" | jq -r .endpoint)
    bucket=$(printf '%s' "${target}" | jq -r .bucket)
    region=$(printf '%s' "${target}" | jq -r '.region // "us-east-1"')
    s3_port=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.urlsplit(sys.argv[1]).port or 443)' "${s3_endpoint}")
    shift
    seaweedfs "${work}"
    s3_key=e2e$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
    s3_secret=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    jq -n --arg k "${s3_key}" --arg s "${s3_secret}" \
        '{identities: [{name: "e2e", credentials: [{accessKey: $k, secretKey: $s}], actions: ["Admin", "Read", "Write", "List", "Tagging"]}]}' \
        > "${work}/s3.json"
    seaweedfs_server "${work}" "${s3_port}" "${work}/s3.json" "${KUBEHENGE_E2E_BACKUP_CERT}" "${KUBEHENGE_E2E_BACKUP_KEY}"
    # shellcheck disable=SC2034 # the sourcing test stops the store with it.
    s3_pid=$!
    until_true 120 "the S3 store takes a bucket" seaweedfs_answers "${work}" s3 -X PUT "$@" -o /dev/null "${s3_endpoint}/${bucket}"
}
s3() { curl -sS --fail --cacert "${KUBEHENGE_E2E_BACKUP_CA}" --aws-sigv4 "aws:amz:${region}:s3" --user "${s3_key}:${s3_secret}" "$@"; }

target_folder() {
    printf '%s' "${target}" | jq -r --arg own "${ns}.$1/$2" 'if (.prefix // "") == "" then $own else .prefix + "/" + $own end'
}

backup_credential() {
    kubectl -n "${ns}" create secret generic "$1.${2:-backup}" --type=kubehenge.dev/user-credential \
        --from-literal=accessKeyID="${s3_key}" --from-literal=secretAccessKey="${s3_secret}"
    kubectl -n "${ns}" label secret "$1.${2:-backup}" "kubehenge.dev/user-credential=${2:-backup}" "kubehenge.dev/credential-cluster=$1"
}

velero_ready() {
    until_true 900 "Velero installed" env KUBECONFIG="$1" kubectl -n velero rollout status deployment/velero --timeout=10s
    until_true 600 "Velero's node agent on every node" env KUBECONFIG="$1" kubectl -n velero rollout status daemonset/node-agent --timeout=10s
    until_true 300 "Velero reaches the S3 store" velero_location_available "$1" default
}
velero_location_available() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
    phase=$(KUBECONFIG="$1" kubectl -n velero get backupstoragelocation "$2" -o jsonpath='{.status.phase}') && [ "${phase}" = Available ]
}

as_identity() {
    identity_config=$1
    identity_token=$(kubectl -n "${ns}" get secret "$2" -o jsonpath='{.data.token}' | base64 -d)
    shift 2
    identity_server=$(KUBECONFIG="${identity_config}" kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
    KUBECONFIG="${identity_config}" kubectl config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' |
        base64 -d > "${identity_config}.identity-ca"
    kubectl --kubeconfig=/dev/null --server="${identity_server}" --certificate-authority="${identity_config}.identity-ca" \
        --token="${identity_token}" "$@"
}

velero_phase() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
    phase=$(KUBECONFIG="$1" kubectl -n velero get "$2" "$3" -o jsonpath='{.status.phase}') || return 1
    case ${phase} in
        "$4") ;;
        Failed | FailedValidation | PartiallyFailed)
            KUBECONFIG="$1" kubectl -n velero get "$2" "$3" -o yaml >&2
            velero_server=$(KUBECONFIG="$1" kubectl -n velero get pods -l name=velero -o name | head -n 1)
            # shellcheck disable=SC2310 # what it prints is only for the reader; the test fails below.
            KUBECONFIG="$1" kubectl -n velero exec "${velero_server}" -c velero -- /velero "$2" describe "$3" --details >&2 || true
            # shellcheck disable=SC2310 # as above.
            KUBECONFIG="$1" kubectl -n velero logs "${velero_server}" -c velero --tail=100 >&2 || true
            fail "$2 $3 ended ${phase}"
            ;;
        *) return 1 ;;
    esac
}

back_up_now() {
    backup_template=$(KUBECONFIG="$1" kubectl -n velero get schedule "${4:-velero-scheduled}" -o json | jq -c .spec.template)
    jq -n --arg n "$3" --argjson spec "${backup_template}" \
        '{apiVersion: "velero.io/v1", kind: "Backup", metadata: {name: $n, namespace: "velero"}, spec: $spec}' |
        as_identity "$1" "$2-backups" create -f -
}

restore_backup() {
    jq -n --arg n "$3" --argjson spec "$4" \
        '{apiVersion: "velero.io/v1", kind: "Restore", metadata: {name: $n, namespace: "velero"}, spec: $spec}' |
        as_identity "$1" "$2-restores" create -f -
    until_true 1200 "restore $3 completed" velero_phase "$1" restore "$3" Completed
}

volume_claim() {
    KUBECONFIG="$1" kubectl apply -f - << EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
  namespace: $2
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
EOF
}

volume_pod() {
    KUBECONFIG="$1" kubectl apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: $3
  namespace: $2
spec:
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: data
      image: ${agnhost}
      args: [pause]
      resources:
        requests: {cpu: 10m, memory: 16Mi}
        limits: {memory: 128Mi}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: data
EOF
}

second_target_restores() {
    second_config=$1 cluster=$2
    other_target=$(printf '%s' "${class_json}" | jq -c --arg t "${KUBEHENGE_E2E_BACKUP_OTHER_TARGET}" \
        '.metadata.annotations["kubehenge.dev/backup-targets"] | fromjson | .[] | select(.name == $t)')
    other_bucket=$(printf '%s' "${other_target}" | jq -r .bucket)
    s3 -X PUT -o /dev/null "${s3_endpoint}/${other_bucket}"
    backup_credential "${cluster}" backup-second
    one_target=$(jq -cn --arg t "${KUBEHENGE_E2E_BACKUP_TARGET}" '{enabled: true, target: $t}')
    two_targets=$(printf '%s' "${one_target}" | jq -c --arg t "${KUBEHENGE_E2E_BACKUP_OTHER_TARGET}" '.secondTarget = $t')
    set_variable backups "${two_targets}"
    until_true 600 "Velero reaches the second target" velero_location_available "${second_config}" second

    second_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
    new_namespace wl e2e-second
    volume_claim "${second_config}" e2e-second
    volume_pod "${second_config}" e2e-second data
    wl -n e2e-second wait --for=condition=Ready pod/data --timeout=10m
    wl -n e2e-second exec data -- sh -c "printf '%s' '${second_marker}' > /data/marker"
    back_up_now "${second_config}" "${cluster}" e2e-second velero-scheduled-second
    until_true 1200 "the backup in the second target completed" velero_phase "${second_config}" backup e2e-second Completed
    wl delete namespace e2e-second --wait --timeout=5m

    all_targets=$(printf '%s' "${class_json}" | jq -r '.metadata.annotations["kubehenge.dev/backup-targets"]')
    first_off=$(printf '%s' "${all_targets}" | jq -c --arg t "${KUBEHENGE_E2E_BACKUP_TARGET}" \
        'map(if .name == $t then .endpoint = "https://192.0.2.1:8333" else . end)')
    class_offers "${cluster}" "${first_off}" first-off
    # shellcheck disable=SC2329 # until_true calls it.
    first_unavailable() {
        # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
        phase=$(KUBECONFIG="${second_config}" kubectl -n velero get backupstoragelocation default -o jsonpath='{.status.phase}') && [ "${phase}" = Unavailable ]
    }
    until_true 600 "the first target switched off" first_unavailable
    restore_backup "${second_config}" "${cluster}" e2e-second '{"backupName":"e2e-second","includedNamespaces":["e2e-second"],"restorePVs":true}'
    wl -n e2e-second wait --for=condition=Ready pod/data --timeout=10m
    restored=$(wl -n e2e-second exec data -- cat /data/marker)
    [ "${restored}" = "${second_marker}" ] || fail "the volume's data did not come back from the second target: ${restored}"
    wl delete namespace e2e-second --wait --timeout=5m
    class_offers "${cluster}" "${all_targets}" all
    until_true 600 "the first target back" velero_location_available "${second_config}" default

    set_variable backups "${one_target}"
    until_true 600 "the second schedule removed" absent wl -n velero get schedule velero-scheduled-second
    until_true 600 "the second location removed" absent wl -n velero get backupstoragelocation second
    second_folder=$(target_folder "${cluster}" velero)
    s3 "${s3_endpoint}/${other_bucket}?list-type=2&prefix=${second_folder}/backups/e2e-second/" |
        grep -q "<Key>${second_folder}/backups/e2e-second/velero-backup.json</Key>" ||
        fail "removing the second target took its stored backups"
}

class_offers() {
    jq -n --arg t "$2" '{metadata: {annotations: {"kubehenge.dev/backup-targets": $t}}}' > "${work}/targets.json"
    webhook_retried kubectl -n kubehenge-system patch clusterclass "${class}" --type=merge --patch-file "${work}/targets.json"
    webhook_retried kubectl -n "${ns}" annotate cluster "$1" --overwrite "e2e/targets=$3"
}
