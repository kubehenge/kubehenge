#!/bin/sh
# shellcheck disable=SC2154 # the sourcing test's cluster and S3 store.
# The kubehenge command's etcd snapshots, defragmentation, backups and restores, and the web page's
# routes where the command has none. Sourced by workload-cluster.sh, whose S3 store serves and whose
# cluster keeps its etcd snapshots in it.

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext subjectAltName=IP:127.0.0.1 -keyout "${work}/interface.key" -out "${work}/interface.crt" 2> /dev/null
KUBECONFIG=${creator_config:-${KUBECONFIG}} "${kubehenge}" serve --listen 127.0.0.1:18443 --namespace "${ns}" \
    --tls-cert "${work}/interface.crt" --tls-key "${work}/interface.key" > "${work}/interface.log" 2>&1 &
interface_pid=$!
export KUBEHENGE_LOGIN_FILE="${work}/login.json"
logged_in() { "${kubehenge}" login https://127.0.0.1:18443 --ca "${work}/interface.crt" > /dev/null; }
until_true 60 "kubehenge login to the interface, with the token" logged_in
kh() { "${kubehenge}" cluster "$@" -n "${ns}"; }
web_token=$(jq -r .token "${KUBEHENGE_LOGIN_FILE}")
# web <path under the cluster> [<curl argument>...]
web() {
    web_path=$1
    shift
    curl -sS --fail-with-body --cacert "${work}/interface.crt" -H "Authorization: PVEAPIToken=${web_token}" "$@" \
        "https://127.0.0.1:18443/api/clusters/${ns}/${name}/${web_path}"
}
annotation() { kubectl -n "${ns}" get cluster "${name}" -o json | jq -r --arg a "kubehenge.dev/$1" '.metadata.annotations[$a] // ""'; }

step "etcd snapshots and defragmentation through the kubehenge command"
cli_before=$(annotation etcd-snapshot | jq -r .name)
until_true 300 "kubehenge asks for an etcd snapshot" kh etcd-snapshots take "${name}"
until_true 900 "the etcd snapshot the command asked for" snapshot_taken
cli_taken=$(annotation etcd-snapshot)
cli_snapshot=$(printf '%s' "${cli_taken}" | jq -r .name)
[ "${cli_snapshot}" != "${cli_before}" ] || fail "the command's request took no new snapshot"
kh etcd-snapshots list "${name}" -o json | jq -e --arg s "${cli_snapshot}" 'any(.snapshots[]; .name == $s)' > /dev/null ||
    fail "the command does not list snapshot ${cli_snapshot}"
s3 -o /dev/null "${s3_endpoint}/${bucket}/${etcd_prefix}/${cli_snapshot}"
kh etcd-snapshots download "${name}" "${cli_snapshot}" --file "${work}/command.db"
cli_sum=$(sha256sum "${work}/command.db" | cut -d ' ' -f 1)
[ "${cli_sum}" = "$(printf '%s' "${cli_taken}" | jq -r .sha256)" ] ||
    fail "the downloaded snapshot does not have the SHA-256 it was taken with"
web "etcd-snapshots/${cli_snapshot}/restore-plan" |
    jq -e --arg s "${cli_snapshot}" '.snapshot.name == $s and (.steps | length > 0)' > /dev/null ||
    fail "no restore plan for snapshot ${cli_snapshot}"
defrag_before=$(annotation etcd-defragmented)
until_true 300 "kubehenge asks for a defragmentation" kh etcd defrag "${name}"
defragmented() {
    defrag=$(annotation etcd-defragmented) && [ "${defrag}" != "${defrag_before}" ]
}
until_true 900 "etcd defragmented" defragmented
printf '%s' "${defrag}" | jq -e '(.members | length > 0) and (.error // "") == ""' > /dev/null ||
    fail "the defragmentation failed: ${defrag}"

step "a namespace backed up and restored through kubehenge, the schedule changed and the backup deleted"
set_variable backups "{\"enabled\":true,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}"
velero_ready "${work}/workload"
wl create namespace e2e-command
wl -n e2e-command create configmap marker --from-literal=marker="${etcd_marker}"
# Which namespaces a backup offers to restore is read from their pods and claims. This one stays unbound.
printf '%s' '{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"unbound"},"spec":{"storageClassName":"","accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}}' |
    wl -n e2e-command apply -f -
backed_up() { cli_said=$(kh backup "${name}"); }
until_true 300 "kubehenge starts a backup" backed_up
cli_backup=$(printf '%s' "${cli_said}" | sed -n 's/^backup \([^ ]*\) of .*/\1/p')
[ -n "${cli_backup}" ] || fail "the command names no backup: ${cli_said}"
until_true 900 "backup ${cli_backup} completed" velero_phase "${work}/workload" backup "${cli_backup}" Completed
sse_key=$(kubectl -n "${ns}" get secret "${name}-backup-keys" -o jsonpath='{.data.sse-c-key}')
sse_md5=$(printf '%s' "${sse_key}" | base64 -d | openssl dgst -md5 -binary | base64)
s3 -H 'x-amz-server-side-encryption-customer-algorithm: AES256' -H "x-amz-server-side-encryption-customer-key: ${sse_key}" \
    -H "x-amz-server-side-encryption-customer-key-MD5: ${sse_md5}" \
    -o /dev/null "${s3_endpoint}/${bucket}/${prefix}/backups/${cli_backup}/velero-backup.json"
kh backups list "${name}" -o json | jq -e --arg b "${cli_backup}" 'any(.backups[]; .name == $b and .phase == "Completed")' > /dev/null ||
    fail "the command does not list backup ${cli_backup}"
web "backups/${cli_backup}/namespaces" | jq -e '.present | index("e2e-command")' > /dev/null ||
    fail "the backup does not offer namespace e2e-command"
web "backups/${cli_backup}/log" | jq -e '.lines | length > 0' > /dev/null || fail "the backup has no log"
wl delete namespace e2e-command --wait --timeout=5m
until_true 300 "kubehenge starts a restore" kh restore "${name}" --backup "${cli_backup}" --namespaces e2e-command
cli_restore=$(kh backups list "${name}" -o json | jq -r --arg b "${cli_backup}" '.restores[] | select(.backup == $b) | .name')
until_true 900 "restore ${cli_restore} completed" velero_phase "${work}/workload" restore "${cli_restore}" Completed
restored=$(wl -n e2e-command get configmap marker -o jsonpath='{.data.marker}')
[ "${restored}" = "${etcd_marker}" ] || fail "the restore did not bring the ConfigMap back"
web "restores/${cli_restore}/results" | jq -e '[.errors | .. | strings] | length == 0' > /dev/null ||
    fail "the restore's results hold errors"
web "restores/${cli_restore}/log" | jq -e '.lines | length > 0' > /dev/null || fail "the restore has no log"

# Twelve hours off, so that the schedule takes no backup of its own here.
cli_hour=$((($(date -u +%-H) + 12) % 24))
until_true 300 "kubehenge changes the backup schedule" kh backup-schedule "${name}" --schedule "30 ${cli_hour} * * *" \
    --time-zone Europe/Zurich --retention-days 14 --no-wait
rescheduled() {
    wl -n velero get schedule velero-scheduled -o json |
        jq -e --arg s "CRON_TZ=Europe/Zurich 30 ${cli_hour} * * *" '.spec.schedule == $s and .spec.template.ttl == "336h0m0s"' > /dev/null
}
until_true 600 "Velero's schedule changed" rescheduled

web "backups/${cli_backup}" -X DELETE -H 'Content-Type: application/json' -d "{\"confirm\":\"${cli_backup}\"}" > /dev/null
until_true 600 "backup ${cli_backup} deleted" absent wl -n velero get backups.velero.io "${cli_backup}"
left=$(s3 "${s3_endpoint}/${bucket}?list-type=2&prefix=${prefix}/backups/${cli_backup}/")
case ${left} in
    *"<Key>"*) fail "the store still holds the deleted backup: ${left}" ;;
    *) ;;
esac
wl delete namespace e2e-command --wait --timeout=5m
set_variable backups "{\"enabled\":false,\"target\":\"${KUBEHENGE_E2E_BACKUP_TARGET}\"}"
until_true 900 "Velero removed" absent wl get namespace velero
kill "${interface_pid}" 2> /dev/null || true
interface_pid=
# Before the next interface writes the file anew.
scan_text interface "${work}/interface.log"
unset KUBEHENGE_LOGIN_FILE
