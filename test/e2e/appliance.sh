#!/bin/sh
# End-to-end test of the appliance on a Proxmox VE node: stop an install with Ctrl+C, meet an API
# certificate without its intermediate, close the terminal of an install, install it from a release
# archive, sign in with Proxmox VE users, set the management cluster up from the interface,
# place by an HA rule offered to a cluster creator, reach the shared Headlamp behind the interface's
# sign-in, with the plugins it ships and its Helm routes' limits, and log out of a cluster in it,
# snapshot the management cluster's etcd into an S3 store on the node and restore it from the
# appliance, look after both from the appliance's shell, switch automatic upgrades of the management
# cluster on and off, sign in with an API token, restart the service during an apply, start it over an
# upgrade cut off in its swap, upgrade the appliance under the running management cluster through its
# own updater and through install.sh, each rolling back a release whose interface does not start first,
# and then see the management cluster follow on its own, remove the management cluster from the
# interface, restore the appliance from a backup of its container and then remove it, and check that
# Proxmox VE is left as it was. With KUBEHENGE_E2E_DEAD_HOST set (a second node joined, three
# management nodes on the first) it also moves one of them to the second, then loses that node and
# replaces the management node on it.
#
#   test/e2e/appliance.sh <release> <newer release> <newest release> <settings>
#
# Runs as root on the node, as appliance/install.sh does, and needs jq and tmux. The releases are
# archives
# `make dist` built with three versions, in order, and with RELEASE_PUBLIC_KEYS the public half of the
# Ed25519 key in KUBEHENGE_E2E_RELEASE_KEY, as `kubehenge release keygen` wrote it, which signs the
# index the test serves the appliance's updater; <settings> is a JSON file of the management
# cluster's settings as the interface's setup sends them (pkg/appliance/settings.go), with
# offerHARules and apiAuditLog on, headlampActions unset and the default workload pool. The appliance
# is container KUBEHENGE_E2E_APPLIANCE_ID at KUBEHENGE_E2E_APPLIANCE_ADDRESS (with its prefix length)
# on KUBEHENGE_E2E_BRIDGE (default vmbr0), with the gateway KUBEHENGE_E2E_GATEWAY and the name
# servers KUBEHENGE_E2E_DNS; its disk goes on KUBEHENGE_E2E_STORAGE when that is set. The S3 store
# serves on the node at KUBEHENGE_E2E_S3_ADDRESS, an address of the node's the appliance reaches.
#
# A failed run leaves the appliance and whatever it set up, to look at; remove them as
# docs/uninstalling.md says before running it again.
set -eu

usage="usage: $0 <release> <newer release> <newest release> <settings>"
release=${1:?${usage}} newer=${2:?${usage}} newest=${3:?${usage}} settings=${4:?${usage}}
release_key=${KUBEHENGE_E2E_RELEASE_KEY:?}
here=$(dirname "$0")
# shellcheck source=common.sh
. "${here}/common.sh"
# shellcheck source=interface-checks.sh
. "${here}/interface-checks.sh"
# shellcheck source=log-scan.sh
. "${here}/log-scan.sh"
checks_fetch() { checks_fetch_appliance "$@"; }
ctid=${KUBEHENGE_E2E_APPLIANCE_ID:?} address=${KUBEHENGE_E2E_APPLIANCE_ADDRESS:?}
: "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}"
s3_endpoint=https://${KUBEHENGE_E2E_S3_ADDRESS:?}:8333 s3_pid=
install=${here}/../../appliance/install.sh
ip=${address%/*}
ui=https://${ip} headlamp=https://${ip}:8443
# The appliance's certificate is signed by the cluster's CA for its address.
ca=/etc/pve/pve-root-ca.pem
admin=kubehenge-e2e-admin@pve user=kubehenge-e2e-user@pve upgrader=kubehenge-upgrader@pve
# The HA rule offered to cluster creators, and the guest it needs: Proxmox VE takes a rule only for
# HA resources, and a resource only for a guest that exists.
ha_rule=kubehenge-e2e-placement ha_vmid='' spec_vmid=
password=$(head -c 18 /dev/urandom | base64 | tr -d '/+=')
passphrase=$(head -c 24 /dev/urandom | base64 | tr -d '/+=')
work=$(mktemp -d)
audit_waiting=
api_replaced=
# Where Proxmox VE's API takes a certificate of the administrator's own, and where this node's
# trust store takes a CA.
api_certificate=/etc/pve/local/pveproxy-ssl trusted=/usr/local/share/ca-certificates/kubehenge-e2e-api
notify_pids=

finish() {
    status=$?
    if [ "${status}" -ne 0 ] && pct status "${ctid}" > /dev/null 2>&1; then
        echo "-- the appliance's log" >&2
        pct exec "${ctid}" -- journalctl -u kubehenge.service -n 100 --no-pager >&2 || true
    fi
    if [ "${status}" -ne 0 ] && [ -n "${audit_waiting}" ]; then
        # A failure here must not keep the cleanup below from running.
        set +e
        audit_report
    fi
    [ "${status}" -eq 0 ] || seaweedfs_errors "${work}"
    [ "${status}" -eq 0 ] || stuck_state
    # shellcheck disable=SC2310 # there is a server only when a step left one.
    terminal kill-server > /dev/null 2>&1 || true
    [ -z "${api_replaced}" ] || own_api_certificate
    if [ -n "${ha_vmid}" ]; then
        pvesh delete "/cluster/ha/rules/${ha_rule}" > /dev/null 2>&1 || true
        pvesh delete "/cluster/ha/resources/vm:${ha_vmid}" > /dev/null 2>&1 || true
        qm destroy "${ha_vmid}" --purge > /dev/null 2>&1 || true
    fi
    [ -z "${spec_vmid}" ] || qm destroy "${spec_vmid}" --purge > /dev/null 2>&1 || true
    # shellcheck disable=SC2086 # a list of process IDs.
    [ -z "${notify_pids}" ] || kill ${notify_pids} || true
    for u in "${admin}" "${user}" kubehenge-e2e-totp@pve; do
        pvesh delete "/access/users/${u}" > /dev/null 2>&1 || true
    done
    [ -z "${s3_pid}" ] || seaweedfs_stop "${s3_pid}"
    rm -rf "${work}"
}
trap finish EXIT

# headlamp_post <cookie jar> <URL> <JSON> [curl arguments...]: a request that changes something, as
# Headlamp's own pages post it, from their origin.
headlamp_post() {
    jar=$1 url=$2 json=$3
    shift 3
    request "${jar}" -H "Origin: ${headlamp}" -H 'Content-Type: application/json' -d "${json}" "$@" "${url}"
}

# upgrader_is <present|absent> <message>: checks whether Proxmox VE has the user automatic upgrades
# of the management cluster act as.
upgrader_is() {
    if pvesh get "/access/users/${upgrader}" --output-format json < /dev/null > /dev/null 2>&1; then
        [ "$1" = present ] || fail "$2"
    else
        [ "$1" = absent ] || fail "$2"
    fi
}

# s3<curl arguments...>: a request to the S3 store, signed with the test's key.
s3() {
    curl -sS --fail --cacert "${work}/s3/ca.crt" --aws-sigv4 aws:amz:us-east-1:s3 --user "${s3_key}:${s3_secret}" "$@"
}

# snapshot_taken <name>: whether the backups of the management cluster's etcd took a snapshot other
# than the one named; one that failed fails the test with why.
snapshot_taken() {
    expect 200 "the etcd backups" request "${work}/admin.jar" "${ui}/api/appliance/etcd-backups"
    if jq -e '(.error // "") != ""' "${work}/body" > /dev/null; then
        fail_with_body "the snapshot failed"
    fi
    jq -e --arg not "$1" '(.taking | not) and .last.name != null and .last.name != $not' "${work}/body" > /dev/null
}

# dns01_set <true|false>: whether the DNS-01 credential for every cluster, a Secret in the management
# cluster, is stored, as the interface reads it.
dns01_set() {
    request "${work}/admin.jar" "${ui}/api/credentials/dns01"
    got=$(cat "${work}/status")
    [ "${got}" = 200 ] && jq -e --argjson set "$1" '(.set // false) == $set' "${work}/body" > /dev/null
}

# headlamp_serves: whether Headlamp's own page comes through the interface's sign-in.
headlamp_serves() {
    request "${work}/admin.jar" "${headlamp}/"
    got=$(cat "${work}/status")
    [ "${got}" = 200 ] && grep -q Headlamp "${work}/body"
}

# headlamp_offers_actions: whether Headlamp's plugin list holds the app catalog it ships, which the
# gate leaves out until it has read that the actions are on.
headlamp_offers_actions() {
    request "${work}/admin.jar" "${headlamp}/plugins"
    got=$(cat "${work}/status")
    [ "${got}" = 200 ] && jq -e 'any(.[]; .path == "static-plugins/app-catalog")' "${work}/body" > /dev/null
}

# upgrade_rolled_back <release> <version installed>: checks that install.sh --upgrade put the
# release installed back, saying why.
upgrade_rolled_back() {
    upgrade "$1"
    to=$(version_of "$1")
    if [ "${upgraded}" -eq 0 ] || ! grep -q "release ${to} did not start: the interface .*did not answer within .*\. Rolled back to $2\$" "${work}/upgrade.log"; then
        cat "${work}/upgrade.log" >&2
        fail "install.sh --upgrade to ${to} did not roll back to $2"
    fi
    runs "$2"
}

# cli<user> <arguments...>: the kubehenge appliance command in the appliance, after a login as the
# user with the test's password, the state passphrase at hand; its output in $work/cli and whether
# it succeeded in $cli_ok.
cli() {
    who=$1
    shift
    cli_ok=true
    {
        pct exec "${ctid}" -- kubehenge login https://127.0.0.1 --ca "${cli_ca:-/etc/kubehenge/tls.crt}" \
            --user "${who}" --password-file /root/e2e-password &&
            pct exec "${ctid}" -- kubehenge appliance "$@"
    } > "${work}/cli" 2>&1 < /dev/null || cli_ok=false
}

# cli_says <true|false> <text> <what>: checks how the last cli ended and that it said the text.
cli_says() {
    if [ "${cli_ok}" != "$1" ] || ! grep -qF -- "$2" "${work}/cli"; then
        head -c 2000 "${work}/cli" >&2
        fail "$3"
    fi
}

# pool_made: whether OpenTofu has made the management cluster's pool. A run that ended first fails.
pool_made() {
    setup_status
    job_was apply running false
    list '.[] | .poolid' /pools | grep -qx kubehenge-management
}

# token_refused <true|false>: whether the interface says the management cluster refuses its token.
token_refused() {
    setup_status
    jq -e --argjson r "$1" '(.tokenRefused // false) == $r' "${work}/body" > /dev/null
}

# classes_read: whether the interface reads the management cluster's ClusterClasses.
# shellcheck disable=SC2310 # a refused read is the poll's answer
classes_read() {
    request "${work}/admin.jar" "${ui}/api/classes" || return 1
    got=$(cat "${work}/status")
    [ "${got}" = 200 ]
}

# upgrade_status: the updater's last result as the interface shows it, in $work/body, signing in
# again once a restart ended the session; fails while the interface does not answer.
# shellcheck disable=SC2310 # a request the restarting interface does not answer is the poll's answer
upgrade_status() {
    request "${work}/admin.jar" "${ui}/api/appliance/upgrades" 2> /dev/null || return 1
    got=$(cat "${work}/status")
    if [ "${got}" = 401 ]; then
        body=$(jq -n --arg u "${admin}" --arg p "${password}" '{username: $u, password: $p}')
        request "${work}/admin.jar" -H 'Content-Type: application/json' -d "${body}" "${ui}/api/session" || return 1
        admin_csrf=$(jq -r '.csrf // ""' "${work}/body")
        request "${work}/admin.jar" "${ui}/api/appliance/upgrades" || return 1
        got=$(cat "${work}/status")
    fi
    [ "${got}" = 200 ]
}

# updater_done <version>: whether the updater's upgrade to the version has ended.
# shellcheck disable=SC2310 # as upgrade_status
updater_done() {
    upgrade_status && jq -e --arg to "$1" '.status.to == $to and .status.state != "updating"' "${work}/body" > /dev/null
}

# remove_ha_rule: takes the test's HA rule, its resource and guest away again, in the order Proxmox
# VE allows.
remove_ha_rule() {
    [ -n "${ha_vmid}" ] || return 0
    pvesh delete "/cluster/ha/rules/${ha_rule}" > /dev/null
    pvesh delete "/cluster/ha/resources/vm:${ha_vmid}" > /dev/null
    qm destroy "${ha_vmid}" --purge > /dev/null
    ha_vmid=
}

# The patched CSI plugin's marker on a VM whose protection it lifted to detach a volume
# (scripts/proxmox-csi-patches). It sets the protection again once the detach ends.
csi_marker="proxmox-csi-plugin lifted this VM's protection to detach a volume and sets it again."

# volume_settled: whether the backup volume's attachment is neither coming nor going, so that no
# CSI detach is due. A detach lifts the protection of the VM the volume leaves and sets it again
# when it ends.
volume_settled() {
    mapi GET /apis/storage.k8s.io/v1/volumeattachments
    seen=$(jq -c --arg pv "${backup_pv}" '[.items[] | select(.spec.source.persistentVolumeName == $pv) |
        {node: .spec.nodeName, attached: .status.attached, deleting: (.metadata.deletionTimestamp != null)}]' "${work}/body")
    jq -e --arg pv "${backup_pv}" '[.items[] | select(.spec.source.persistentVolumeName == $pv)] |
        all(.metadata.deletionTimestamp == null and .status.attached == true)' "${work}/body" > /dev/null
}

# unmarked <node> <vmid>: whether the VM carries no marker of a CSI detach in flight. Its
# configuration is left in $work/vm-config.
unmarked() {
    pvesh get "/nodes/$1/qemu/$2/config" --output-format json < /dev/null > "${work}/vm-config"
    seen="VM $2 carries the CSI plugin's marker"
    jq -e --arg m "${csi_marker}" '(.description // "") | contains($m) | not' "${work}/vm-config" > /dev/null
}

# lift_management_protection <node> <vmid>: checks that a management VM carries the protection the
# setup gives it, then lifts it. A step that loses a VM by accident stands for an administrator who
# lifted it first, since Proxmox VE refuses to delete a protected VM. The lift waits for a detach on
# the VM to end, as volume_settled waits for one to come. The digest has Proxmox VE refuse the lift
# once the plugin changed the configuration since it was read, and the next round reads it again.
lift_management_protection() {
    until_true 300 "the protection of management VM $2 lifted" protection_lifted "$1" "$2"
}

# protection_lifted <node> <vmid>: lifts a management VM's protection when no CSI detach is in
# flight, against the configuration just read.
protection_lifted() {
    # shellcheck disable=SC2310 # unmarked is a predicate here; its status is the answer.
    unmarked "$1" "$2" || return 1
    jq -e '.protection == 1' "${work}/vm-config" > /dev/null || fail "management VM $2 is not protected"
    digest=$(jq -r .digest "${work}/vm-config")
    seen=$(pvesh set "/nodes/$1/qemu/$2/config" --protection 0 --digest "${digest}" < /dev/null 2>&1 > /dev/null)
}

# delete_management_vm <node> <vmid>: deletes a stopped management VM whose protection was lifted,
# lifting it again when a detach that began since set it back.
delete_management_vm() {
    if pvesh get "/nodes/$1/qemu/$2/config" --output-format json < /dev/null | jq -e '.protection == 1' > /dev/null; then
        lift_management_protection "$1" "$2"
    fi
    pvesh delete "/nodes/$1/qemu/$2" --purge 1 > /dev/null
}

# rules_offered <node>: whether the user without privileges on / is offered the test's HA rule, by
# its name and node alone.
rules_offered() {
    request "${work}/user.jar" "${ui}/api/proxmox/ha-rules"
    got=$(cat "${work}/status")
    [ "${got}" = 200 ] &&
        jq -e --arg r "${ha_rule}" --arg n "$1" \
            '.readable and .offered and .rules == [{rule: $r, nodes: [$n], allowed: [$n]}]' "${work}/body" > /dev/null
}

# terminal <tmux arguments...>: the terminal the full-screen installer runs in, with no status line
# to take a row, and kept open once the installer ends so that its last screen can be read.
terminal() {
    printf 'set -g status off\nset -g remain-on-exit on\n' > "${work}/tmux.conf"
    tmux -u -L kubehenge-e2e -f "${work}/tmux.conf" "$@"
}

# summary_shown: whether the installer in the terminal shows its summary, else answers the screen
# it shows with Enter. The screen is left in $work/screen.
summary_shown() {
    terminal capture-pane -p -t installer > "${work}/screen"
    seen=$(cat "${work}/screen")
    if grep -q 'If it fails' "${work}/screen"; then
        return 0
    fi
    if grep -q 'enter ' "${work}/screen"; then
        terminal send-keys -t installer Enter
    fi
    return 1
}

# flat: its input on one line, a value the installer wrapped at a space or after a hyphen whole
# again, and one it wrapped inside a word not.
flat() {
    tr '\n' ' ' | tr -s ' ' | sed 's/- /-/g'
}

# unpacking: waits until Proxmox VE unpacks the appliance's template.
unpacking() {
    # shellcheck disable=SC2016 # the inner shell's argument.
    timeout 600 sh -c 'until pgrep -f "$1" > /dev/null; do sleep 0.1; done' sh "^tar xpf .*/lxc/${ctid}/rootfs"
}

installer_ended() {
    ! pgrep -f "bin/kubehenge install --ctid ${ctid} " > /dev/null
}

# installer_dirs: the directories install.sh and the installer make for a run.
installer_dirs() {
    find "${TMPDIR:-/tmp}" -maxdepth 1 \( -name 'tmp.*' -o -name 'kubehenge-install-*' \) | sort
}

# nothing_left <what stopped the install>: no container, and no lock on its configuration.
nothing_left() {
    [ ! -e "/etc/pve/lxc/${ctid}.conf" ] || fail "$1 left container ${ctid}"
    # Proxmox VE keeps the lock's file after every use, so what counts is that nothing holds it.
    flock -n "/run/lock/lxc/pve-config-${ctid}.lock" true || fail "$1 left container ${ctid}'s configuration locked"
}

# api_serves <CA file>: whether Proxmox VE's API answers with a certificate the file vouches for.
api_serves() {
    curl -sS --cacert "$1" -o /dev/null "https://$(hostname):8006/" 2> /dev/null
}

# own_api_certificate: the API and the trust store as Proxmox VE left them.
own_api_certificate() {
    rm -f "${api_certificate}.pem" "${api_certificate}.key" "${trusted}"-*.crt
    update-ca-certificates --fresh > /dev/null
    systemctl restart pveproxy
    api_replaced=
}

# signed <name> <CA's name> <extensions>: a key and a certificate of the CA's for it, in $work/api.
signed() {
    openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=kubehenge-e2e-api-$1" \
        -keyout "${work}/api/$1.key" -out "${work}/api/$1.csr" 2> /dev/null
    printf '%s\n' "$3" > "${work}/api/$1.cnf"
    openssl x509 -req -in "${work}/api/$1.csr" -CA "${work}/api/$2.crt" -CAkey "${work}/api/$2.key" \
        -CAcreateserial -days 2 -extfile "${work}/api/$1.cnf" -out "${work}/api/$1.crt" 2> /dev/null
}

# dry_run <true|false> <what the output says> [flags...]: checks whether install.sh --dry-run
# succeeds and that it says the text.
dry_run() {
    want=$1 text=$2 got=true
    shift 2
    # shellcheck disable=SC2310 # its status is what the check below compares.
    with_install_flags "${release}" sh "${install}" --dry-run "$@" < /dev/null > "${work}/dry-run" 2>&1 || got=false
    # shellcheck disable=SC2310 # flat joins lines, and grep's status is the answer.
    if [ "${got}" != "${want}" ] || ! flat < "${work}/dry-run" | grep -qF -- "${text}"; then
        cat "${work}/dry-run" >&2
        fail "with a leaf-only API certificate, install.sh --dry-run $* did not end ${want} saying: ${text}"
    fi
}

if pct status "${ctid}" > /dev/null 2>&1; then
    fail "container ${ctid} exists already"
fi
pvesh create /access/users --userid "${admin}" --password "${password}" > /dev/null
pveum acl modify / --users "${admin}" --roles Administrator
pvesh create /access/users --userid "${user}" --password "${password}" > /dev/null
inventory > "${work}/before"

step "an S3 store on the node, offered as a backup target"
mkdir -p "${work}/s3"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-e2e-s3-ca \
    -keyout "${work}/s3/ca.key" -out "${work}/s3/ca.crt" 2> /dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=kubehenge-e2e-s3 \
    -keyout "${work}/s3/tls.key" -out "${work}/s3/tls.csr" 2> /dev/null
printf 'subjectAltName = IP:%s\nextendedKeyUsage = serverAuth\n' "${KUBEHENGE_E2E_S3_ADDRESS}" > "${work}/s3/san.cnf"
openssl x509 -req -in "${work}/s3/tls.csr" -CA "${work}/s3/ca.crt" -CAkey "${work}/s3/ca.key" -CAcreateserial \
    -CAserial "${work}/s3/ca.srl" -days 2 -extfile "${work}/s3/san.cnf" -out "${work}/s3/tls.crt" 2> /dev/null
seaweedfs "${work}"
s3_key=e2e$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
s3_secret=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
# Anyone may read the releases bucket, as anyone may download a published release.
jq -n --arg k "${s3_key}" --arg s "${s3_secret}" '{identities: [
    {name: "e2e", credentials: [{accessKey: $k, secretKey: $s}, {accessKey: ($k + "next"), secretKey: ($s + "next")}], actions: ["Admin", "Read", "Write", "List", "Tagging"]},
    {name: "anonymous", actions: ["Read:releases"]}]}' > "${work}/s3/s3.json"
seaweedfs_server "${work}" 8333 "${work}/s3/s3.json" "${work}/s3/tls.crt" "${work}/s3/tls.key"
s3_pid=$!
until_true 120 "the S3 store takes a bucket" seaweedfs_answers "${work}" s3 -X PUT -o /dev/null "${s3_endpoint}/kubehenge-e2e"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
jq --arg e "${s3_endpoint}" --rawfile ca "${work}/s3/ca.crt" \
    '.backupTargets = [{name: "e2e", endpoint: $e, bucket: "kubehenge-e2e", prefix: "ci", caCertificate: $ca}]' \
    "${settings}" > "${work}/settings.json"

step "releases for the appliance's updater, in an index signed with the test's release key"
first_version=$(version_of "${release}")
newer_version=$(version_of "${newer}")
newest_version=$(version_of "${newest}")
# A release whose interface does not start, newer than all three: the newest with its binary
# behind a wrapper that fails to serve and does all else, the health check included. The install
# command runs it on the node first, so the wrapper finds the binary beside itself.
broken_version=$(printf '%s' "${newest_version}" | awk -F. '{ printf "%d.%d.%d", $1, $2, $3 + 1 }')
mkdir "${work}/broken"
tar -xzf "${newest}" -C "${work}/broken"
mkdir "${work}/broken/share/kubehenge/broken"
mv "${work}/broken/bin/kubehenge" "${work}/broken/share/kubehenge/broken/kubehenge"
cat > "${work}/broken/bin/kubehenge" << 'EOF'
#!/bin/sh
if [ "${1:-}" = serve ]; then
    echo "kubehenge: this release is broken on purpose" >&2
    exit 1
fi
exec "$(dirname "$0")/../share/kubehenge/broken/kubehenge" "$@"
EOF
chmod 0755 "${work}/broken/bin/kubehenge"
echo "${broken_version}" > "${work}/broken/share/kubehenge/VERSION"
broken=${work}/kubehenge_${broken_version}_linux_amd64.tar.gz
tar -czf "${broken}" --owner=0 --group=0 -C "${work}/broken" .
rm -rf "${work}/broken"
# The updater is offered the newer release and the broken one; install.sh is given the others.
releases=${s3_endpoint}/releases
until_true 60 "the S3 store takes the releases bucket" s3 -X PUT -o /dev/null "${releases}"
for archive in "${newer}" "${broken}"; do
    s3 -T "${archive}" -o /dev/null "${releases}/${archive##*/}"
done
newer_sum=$(sha256sum "${newer}" | cut -d ' ' -f 1)
broken_sum=$(sha256sum "${broken}" | cut -d ' ' -f 1)
# shellcheck disable=SC2016 # jq's variables, not the shell's.
jq -n --arg base "${releases}" --arg nv "${newer_version}" --arg na "${newer##*/}" --arg ns "${newer_sum}" \
    --arg bv "${broken_version}" --arg bfile "${broken##*/}" --arg bs "${broken_sum}" \
    '{expires: (now + 14 * 86400 | floor | todate), releases: [{version: $nv, url: "\($base)/\($na)", sha256: $ns}, {version: $bv, url: "\($base)/\($bfile)", sha256: $bs}]}' \
    > "${work}/index.json"
# Signed by the first release's own binary, which checks the key against the one it trusts.
tar -xzOf "${release}" ./bin/kubehenge > "${work}/kubehenge"
chmod 0755 "${work}/kubehenge"
"${work}/kubehenge" release sign "${release_key}" "${work}/index.json"
s3 -T "${work}/index.json" -o /dev/null "${releases}/index.json"
s3 -T "${work}/index.json.sig" -o /dev/null "${releases}/index.json.sig"

step "Ctrl+C while Proxmox VE unpacks the appliance's template leaves no container"
if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    echo "skipped: the plain appliance lane covers it, and nothing this lane adds changes it"
else
    install_appliance "${install}" "${release}" > "${work}/cancelled" 2>&1 &
    installing=$!
    # shellcheck disable=SC2310 # a predicate, its status is the answer.
    if ! unpacking; then
        kill "${installing}" 2> /dev/null || true
        cat "${work}/cancelled" >&2
        fail "Proxmox VE never unpacked the appliance's template"
    fi
    # The terminal's Ctrl+C reaches the installer alone: its pct runs in a process group of its own.
    pkill -INT -f "bin/kubehenge install --ctid ${ctid} " || fail "there is no installer to interrupt"
    if wait "${installing}"; then
        fail "install.sh succeeded although Ctrl+C stopped it"
    fi
    if ! grep -qx 'kubehenge: the command was stopped' "${work}/cancelled" ||
        grep -q 'could not be removed' "${work}/cancelled"; then
        cat "${work}/cancelled" >&2
        fail "the installer did not stop cleanly on Ctrl+C"
    fi
    nothing_left "Ctrl+C"

    step "a node whose API sends its certificate without the intermediate is trusted, or told what is missing"
    [ ! -e "${api_certificate}.pem" ] || fail "the node has an API certificate of its own already"
    mkdir "${work}/api"
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-e2e-api-root \
        -keyout "${work}/api/root.key" -out "${work}/api/root.crt" 2> /dev/null
    signed intermediate root 'basicConstraints = critical,CA:TRUE'
    names="DNS:$(hostname),DNS:$(hostname -f)"
    for own in $(hostname -I); do
        names="${names},IP:${own}"
    done
    signed leaf intermediate "subjectAltName = ${names}
extendedKeyUsage = serverAuth"
    cat "${work}/api/intermediate.crt" "${work}/api/root.crt" > "${work}/api/chain.crt"
    api_replaced=1
    cp "${work}/api/leaf.key" "${api_certificate}.key"
    cp "${work}/api/leaf.crt" "${api_certificate}.pem"
    systemctl restart pveproxy
    until_true 60 "the API to serve the leaf" api_serves "${work}/api/chain.crt"
    dry_run false 'CN=kubehenge-e2e-api-leaf'
    dry_run false 'Give the CA that signed it with --proxmox-ca'
    dry_run false 'Add the certificate of CN=kubehenge-e2e-api-intermediate to the file' --proxmox-ca "${work}/api/root.crt"
    dry_run true "API CA ${work}/api/chain.crt" --proxmox-ca "${work}/api/chain.crt"
    cp "${work}/api/root.crt" "${trusted}-root.crt"
    cp "${work}/api/intermediate.crt" "${trusted}-intermediate.crt"
    update-ca-certificates > /dev/null
    # OpenSSL may complete the served chain once the store holds it, so either CA may be named.
    dry_run true 'trust store: CN=kubehenge-e2e-api-'
    own_api_certificate
    until_true 60 "the API to serve the node's own certificate again" api_serves "${ca}"

    step "a terminal of 80x24 shows the installer's summary whole"
    # shellcheck disable=SC2310 # its failure is the message below.
    with_install_flags "${release}" sh "${install}" --dry-run < /dev/null > "${work}/plan" 2>&1 || {
        cat "${work}/plan" >&2
        fail "install.sh --dry-run failed"
    }
    installer_dirs > "${work}/dirs-before"
    with_install_flags "${release}" terminal new-session -d -s installer -x 80 -y 24 sh "${install}"
    until_true 300 "the installer's summary" summary_shown
    size=$(terminal display-message -p -t installer '#{pane_width}x#{pane_height}')
    [ "${size}" = 80x24 ] || fail "the installer ran in a terminal of ${size}"
    flat < "${work}/screen" > "${work}/flat"
    # The plain plan's rows, but the last, which says what a question would settle.
    {
        sed -n '/^Dry run, nothing changed/,$p' "${work}/plan" | grep '^  ' | grep -v '^  If it fails'
        echo 'If it fails you choose to keep or remove the container'
        echo 'Summary · Install · Done'
        echo '← Install →'
        echo 'enter confirm ctrl+c quit'
    } > "${work}/rows"
    while read -r row; do
        row=$(printf '%s' "${row}" | flat)
        if ! grep -qF -- "${row}" "${work}/flat"; then
            cat "${work}/screen" >&2
            fail "the summary in 80x24 does not show this whole: ${row}"
        fi
    done < "${work}/rows"

    step "closing the terminal while Proxmox VE unpacks the appliance's template leaves no container"
    terminal send-keys -t installer Enter
    # shellcheck disable=SC2310 # a predicate, its status is the answer.
    if ! unpacking; then
        terminal capture-pane -p -t installer >&2
        fail "Proxmox VE never unpacked the appliance's template"
    fi
    # The terminal hangs up, as when an SSH client is killed.
    terminal kill-session -t installer
    until_true 180 "the installer to end once its terminal closed" installer_ended
    nothing_left "closing the terminal"
    installer_dirs > "${work}/dirs-after"
    if ! diff "${work}/dirs-before" "${work}/dirs-after" >&2; then
        fail "closing the terminal left the installer's directories (< before, > after)"
    fi
    logged=$(find /var/log -maxdepth 1 -name 'kubehenge-install-*.log' -newer "${work}/dirs-before" -exec grep -l 'run failed: ' {} +)
    [ -n "${logged}" ] || fail "the installer's log does not say that the run stopped"
    # The answers it kept for the next run.
    rm -f /var/lib/kubehenge-install/answers.json
fi

step "install the appliance"
install_appliance "${install}" "${release}"
pct config "${ctid}" > "${work}/config"
nameservers=$(printf '%s' "${KUBEHENGE_E2E_DNS}" | tr , ' ')
for want in 'tags: kubehenge' 'unprivileged: 1' "nameserver: ${nameservers}"; do
    grep -qxF "${want}" "${work}/config" || fail "the container's configuration has no '${want}'"
done
# For the kubehenge appliance commands run in it.
for secret in "password:${password}" "passphrase:${passphrase}" "wrong-passphrase:not-${passphrase}"; do
    printf '%s\n' "${secret#*:}" > "${work}/secret"
    pct push "${ctid}" "${work}/secret" "/root/e2e-${secret%%:*}" --perms 0600
done
rm "${work}/secret"

step "the interface and Headlamp's port, on a certificate the cluster's CA signed for the address"
expect 401 "the session before signing in" request "${work}/none.jar" "${ui}/api/session"
expect 303 "Headlamp before signing in" request "${work}/none.jar" "${headlamp}/"

step "sign-in with Proxmox VE users, and what they may do"
body=$(jq -n --arg u "${admin}" '{username: $u, password: "not the password"}')
expect 401 "a wrong password" request "${work}/none.jar" -H 'Content-Type: application/json' -d "${body}" "${ui}/api/session"
sign_in "${work}/user.jar" "${user}"
user_csrf=${csrf}
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
expect 200 "the setup's status for a user without privileges" request "${work}/user.jar" "${ui}/api/setup"
body_is '.appliance and (.allowed | not) and .job == null' "a user without privileges sees the setup"
setup=$(jq -c --arg p "${passphrase}" '{passphrase: $p, settings: .}' "${work}/settings.json")
expect 403 "a setup by a user without privileges" post "${work}/user.jar" "${user_csrf}" "${ui}/api/setup" "${setup}"
expect 403 "a setup without the session's CSRF token" post "${work}/admin.jar" '' "${ui}/api/setup" "${setup}"
setup_status
body_is '.allowed and (.ready | not)' "the administrator may not set up"

# A setup behind TLS inspection without the Site CA fails on the certificate a node rejects, and the
# same setup with the authority added finishes on its own. Before that, the appliance's own trust
# store holds the root that signs the proxy, as it does where one internal CA signs Proxmox VE and the
# inspection device, and a Site CA of another root is refused before any Apply.
if [ -n "${KUBEHENGE_E2E_SITE_CA_LATER:-}" ]; then
    step "a Site CA of another root is refused before any Apply, though the appliance's store trusts the proxy's root"
    # The store's copy names the root in the bytes the proxy's intermediate uses, so that Go in the
    # container verifies the proxy's chains with it. The nodes trust only their own roots and the Site CA.
    pct push "${ctid}" "${KUBEHENGE_E2E_STORE_CA:?the lane passes no copy of the root for the store}" \
        /usr/local/share/ca-certificates/kubehenge-e2e-internal.crt --perms 0644
    # The system pool is read once per process, so the interface restarts to see the root.
    pct exec "${ctid}" -- sh -c 'update-ca-certificates > /dev/null && systemctl restart kubehenge.service'
    until_true 120 "the interface to answer again" answers
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-e2e-other-root \
        -keyout "${work}/other-root.key" -out "${work}/other-root.pem" 2> /dev/null
    other_check=$(jq -c --rawfile ca "${work}/other-root.pem" '{settings: (. + {siteCA: $ca})}' "${work}/settings.json")
    expect 200 "the check of a Site CA of another root" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/check" "${other_check}"
    body_is '.errors | any(test("Add .* to the Site CA"))' "the check does not tell the Site CA lacks the root the chain ends at"
    body_is '.errors | any(test("Kubehenge e2e inspection root"))' "the check does not name the root the chain ends at"
    other_setup=$(jq -c --arg p "${passphrase}" --rawfile ca "${work}/other-root.pem" '{passphrase: $p, settings: (. + {siteCA: $ca})}' "${work}/settings.json")
    expect 422 "a setup with a Site CA of another root" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${other_setup}"
    body_is '.error | test("Add .* to the Site CA")' "the refused setup does not tell the Site CA lacks the root"
    setup_status
    body_is '.job == null' "the refused setup started a run"
    # The rest of the lane runs with the container's store as installed.
    pct exec "${ctid}" -- sh -c 'rm /usr/local/share/ca-certificates/kubehenge-e2e-internal.crt && update-ca-certificates --fresh > /dev/null && systemctl restart kubehenge.service'
    until_true 120 "the interface to answer again" answers
    sign_in "${work}/user.jar" "${user}"
    user_csrf=${csrf}
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}

    step "a setup behind TLS inspection without the Site CA fails, naming the certificate a node rejected"
    expect 202 "starting the setup without the Site CA" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
    until_true 3600 "the setup without the Site CA to end" job_ended
    body_is '.job.kind == "apply" and .job.state == "failed"' "the setup without the Site CA did not end failed"
    body_has "the failed setup does not name a certificate a node rejected" -r \
        '((.job.error // "") + " " + ((.job.log // []) | join(" "))) | test("certificate"; "i") and test("node"; "i")'
    setup=$(jq -c --arg p "${passphrase}" --rawfile ca "${KUBEHENGE_E2E_SITE_CA_LATER}" \
        '{passphrase: $p, settings: (. + {siteCA: $ca})}' "${work}/settings.json")
fi

# The dead-host lane's members have 3584 MiB, as the other lanes give theirs: the module's variables are
# reached by an override file, since the appliance's root module passes no memory (docs/testing.md).
if [ -n "${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    printf 'module "management" {\n  node_memory_mb     = 3584\n  node_memory_min_mb = 3584\n}\n' > "${work}/memory_override.tf"
    pct exec "${ctid}" -- install -d -o kubehenge -g kubehenge -m 0700 /var/lib/kubehenge/management
    pct push "${ctid}" "${work}/memory_override.tf" /var/lib/kubehenge/management/memory_override.tf \
        --user kubehenge --group kubehenge --perms 0600
    # The setup wants 12 GiB free for the three VMs, which this node has only without its file cache.
    sync
    echo 3 > /proc/sys/vm/drop_caches
fi

if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    step "a running setup cancelled from the appliance's shell"
    echo "skipped: the plain appliance lane covers it, and nothing this lane adds changes it"
else
    step "a running setup cancelled from the appliance's shell, which the setup below carries on from"
    expect 202 "starting the setup to cancel" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
    until_true 1200 "OpenTofu to make the management cluster's pool" pool_made
    cli "${admin}" cancel
    cli_says true "The run ended: failed" "the running setup was not cancelled"
    setup_status
    job_was apply failed false
    body_has "the cancelled setup does not say it was cancelled" '.job.error | contains("the run was cancelled")'
fi

step "set the management cluster up from the interface"
expect 202 "starting the setup" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
expect 409 "a second setup beside it" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
upgrade_refused "${newer}" 'is being applied or removed'
until_true 3600 "the setup to end" job_ended
keep_management_credentials
job_was apply succeeded true
expect 200 "the ClusterClasses" request "${work}/admin.jar" "${ui}/api/classes"
body_is '[.[].name] | contains(["kubehenge-kubeadm", "kubehenge-rke2", "kubehenge-k3s"])' "the interface does not offer the ClusterClasses"
# The settings' extraClusterNamespaces, after the interface's own.
expected_namespaces=$(jq -c '["clusters"] + (.extraClusterNamespaces // [])' "${settings}")
expect 200 "the session" request "${work}/admin.jar" "${ui}/api/session"
body_is ".namespace == \"clusters\" and .namespaces == ${expected_namespaces}" "the interface does not offer the namespaces ${expected_namespaces}"

expect 200 "the release pins, as the interface's own account reads them" request "${work}/admin.jar" "${ui}/api/release-pins"
body_is '.pins == []' "the release pins are not an empty list after the setup"

step "a Proxmox VE API token signs in to the interface and sees the management cluster"
pvesh create "/access/users/${admin}/token/e2e" --privsep 0 --output-format json > "${work}/token.json"
body=$(jq '{id: ."full-tokenid", secret: .value}' "${work}/token.json")
expect 200 "signing in with an API token" request "${work}/token.jar" -H 'Content-Type: application/json' -d "${body}" "${ui}/api/session/token"
expect 200 "the setup's status for the token's session" request "${work}/token.jar" "${ui}/api/setup"
body_is '.allowed and .ready' "the token's session does not see the management cluster ready"
expect 200 "the clusters for the token's session" request "${work}/token.jar" "${ui}/api/clusters"
pvesh delete "/access/users/${admin}/token/e2e"

step "an HA rule offered to a cluster creator without Sys.Audit on /, by its name and nodes alone"
expect 200 "the HA rules for a user who may place no cluster" request "${work}/user.jar" "${ui}/api/proxmox/ha-rules"
body_is '(.readable | not) and .rules == []' "a user who may place no cluster is offered the HA rules"
node=$(hostname)
ha_vmid=$(pvesh get /cluster/nextid --output-format json | jq -r .)
qm create "${ha_vmid}" --name kubehenge-e2e-ha-rule --memory 64 > /dev/null
# Ignored, so that Proxmox VE HA neither starts the guest nor arms a node's watchdog for it.
pvesh create /cluster/ha/resources --sid "vm:${ha_vmid}" --state ignored > /dev/null
pvesh create /cluster/ha/rules --type node-affinity --rule "${ha_rule}" --resources "vm:${ha_vmid}" \
    --nodes "${node}" --strict 1 --comment 'not for cluster creators' > /dev/null
# The workload pool the setup made, where VM.Allocate lets the user create a cluster.
pveum acl modify /pool/kubehenge --users "${user}" --roles PVEVMAdmin
until_true 180 "the HA rule offered to the cluster creator" rules_offered "${node}"
expect 200 "the HA rules for the administrator" request "${work}/admin.jar" "${ui}/api/proxmox/ha-rules"
body_is "(.offered | not) and any(.rules[]; .rule == \"${ha_rule}\" and .comment == \"not for cluster creators\" and .strict)" \
    "the administrator, who holds Sys.Audit on /, does not read the HA rule in full from Proxmox VE"
pveum acl delete /pool/kubehenge --users "${user}" --roles PVEVMAdmin
remove_ha_rule

step "a change made with the management cluster's admin kubeconfig, on Activity with its user"
management_credentials
audit_create() {
    created=$(curl -sS --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" \
        -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
        -d "{\"apiVersion\": \"v1\", \"kind\": \"ConfigMap\", \"metadata\": {\"name\": \"$1\"}}" \
        "${management_api}/api/v1/namespaces/default/configmaps")
    [ "${created}" = 201 ] || fail "creating a ConfigMap with the admin kubeconfig: ${created} instead of 201"
}
# How far the reader got, how long each API server's log is, and whether its container restarted:
# a ConfigMap missing from Activity is either past the reader, in a container's log it never read,
# or never read.
audit_report() {
    echo "-- the Activity check: the API servers" >&2
    management_get '/api/v1/namespaces/kube-system/pods?labelSelector=k8s-app%3Dkube-apiserver' > "${work}/apiservers.json"
    jq -r '.items[] | "\(.metadata.name): \(.status.containerStatuses | map("restarts \(.restartCount), started \(.state.running.startedAt // "not running"), last state \(.lastState | tostring)") | join("; "))"' \
        "${work}/apiservers.json" >&2
    jq -r '.items[].metadata.name' "${work}/apiservers.json" > "${work}/apiservers.txt"
    while read -r pod; do
        management_get "/api/v1/namespaces/kube-system/pods/${pod}/log?timestamps=true" > "${work}/${pod}.log"
        management_get "/api/v1/namespaces/kube-system/pods/${pod}/log?timestamps=true&previous=true" > "${work}/${pod}-previous.log"
        # A refusal is a JSON status with the code. A log is not JSON.
        code=$(jq -r '.code // empty' "${work}/${pod}-previous.log" 2> /dev/null || true)
        for log in "${pod}.log" "${pod}-previous.log"; do
            if [ "${log}" = "${pod}-previous.log" ] && [ -n "${code}" ]; then
                echo "${pod}: no previous container log (${code})" >&2
                continue
            fi
            size=$(wc -c < "${work}/${log}")
            first=$(head -n 1 "${work}/${log}")
            last=$(tail -n 1 "${work}/${log}")
            echo "${log%.log}: ${size} bytes, from ${first%% *} to ${last%% *}" >&2
        done
    done < "${work}/apiservers.txt"
}
audited() {
    request "${work}/admin.jar" "${ui}/api/activity?days=1"
    seen=$(jq -r '[.entries[] | select(.details.via == "kubectl or the API")] |
        if length == 0 then "the reader holds no kubectl entry"
        else "the reader holds \(length) kubectl entries, the newest at \(map(.at) | max)" end' "${work}/body") || seen=
    jq -e '.entries | any(.what == "created configmaps kubehenge-e2e-audit" and .details.via == "kubectl or the API"
        and .details.namespace == "default" and .user != "")' "${work}/body" > /dev/null
}
# The kubelet serves only the current file of a log, so a change made before the interface has
# its stream open on every API server's log can be rotated away unread. The interface says when
# it follows them.
following() {
    setup_status
    seen="the interface does not follow the API servers' logs yet"
    jq -e '.activityFollows' "${work}/body" > /dev/null
}
audit_waiting=1
until_true 300 "the interface to follow the API servers' logs" following
audit_create kubehenge-e2e-audit
until_true 300 "the ConfigMap's creation on Activity" audited
audit_waiting=
handed="handed out the management cluster's credential"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the credential's download is not on Activity with the administrator" --arg u "${admin}" --arg w "${handed}" \
    '.entries | any(.what == $w and .user == $u)'
expect 403 "the appliance's activity for a user without Sys.Audit on /" request "${work}/user.jar" "${ui}/api/activity"

# mapi <method> <path> [object or merge patch]: the management cluster's API with its admin
# kubeconfig, the answer in $work/body.
mapi() {
    rm -f "${work}/body"
    type=application/merge-patch+json
    [ "$1" != POST ] || type=application/json
    code=$(curl -sS --cacert "${work}/management-ca.crt" --cert "${work}/management.crt" --key "${work}/management.key" \
        -o "${work}/body" -w '%{http_code}' -X "$1" -H "Content-Type: ${type}" \
        ${3:+--data "$3"} "${management_api}$2")
    [ "${code}" -lt 300 ] || fail_with_body "$1 $2 answered ${code}"
}

# relayed <true or false>: whether the appliance saved fallback addresses and pods run the relay to them.
relayed() {
    saved=false
    if pct exec "${ctid}" -- test -e /var/lib/kubehenge/proxmox-fallbacks.json; then saved=true; fi
    [ "${saved}" = "$1" ] || fail "the appliance saved fallback addresses: ${saved} instead of $1"
    mapi GET /api/v1/pods
    jq -e --argjson want "$1" '[.items[].spec | (.containers + (.initContainers // []))[] | select(.name == "kubehenge-pve-relay")]
        | (length > 0) == $want' "${work}/body" > /dev/null ||
        fail "pods of the management cluster running the Proxmox VE relay: expected $1"
}
# A Proxmox VE of one node has no other address to fall back to.
if [ -n "${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then relayed true; else relayed false; fi
store_deployment=/apis/apps/v1/namespaces/kubehenge-system/deployments/kubehenge-backup-store
store_ready() {
    mapi GET "${store_deployment}"
    jq -e '(.status.readyReplicas // 0) >= 1' "${work}/body" > /dev/null
}
store_idle() {
    mapi GET "${store_deployment}"
    jq -e --arg idle "$1" '(.spec.replicas | tostring) == $idle' "${work}/body" > /dev/null
}
# volume_snapshots: the etcd snapshots on the backup volume itself, in $work/volume-list, read
# through its store with the store's token, over a port-forward to its pod as the appliance reaches
# it. The store's NetworkPolicy admits nothing else from outside the controller. The test holds the
# store awake as every user does: a wake request of its own, and a scale to one replica where it
# sleeps. Once the request is taken away, the controller puts the store back to its idle replicas.
store_wake=kubehenge.dev/wake-requested-e2e
volume_snapshots() {
    mapi GET "${store_deployment}"
    idle=$(jq -r '.metadata.annotations["kubehenge.dev/idle-replicas"] // "1"' "${work}/body")
    runs_out=$(date -u -d '+30 min' +%Y-%m-%dT%H:%M:%SZ)
    mapi PATCH "${store_deployment}" "{\"metadata\":{\"annotations\":{\"${store_wake}\":\"${runs_out}\"}}}"
    if jq -e '(.spec.replicas // 0) == 0' "${work}/body" > /dev/null; then
        mapi PATCH "${store_deployment}/scale" '{"spec":{"replicas":1}}'
    fi
    until_true 600 "the backup volume's store, ready" store_ready
    mapi GET /api/v1/namespaces/kubehenge-system/secrets/kubehenge-backup-store
    store_token=$(jq -r .data.token "${work}/body" | base64 -d)
    kubectl --server "${management_api}" --certificate-authority "${work}/management-ca.crt" \
        --client-certificate "${work}/management.crt" --client-key "${work}/management.key" \
        -n kubehenge-system port-forward deployment/kubehenge-backup-store 0:8080 > "${work}/store-forward" 2>&1 &
    forward_pid=$!
    await_forward "${work}/store-forward" "${forward_pid}"
    port=${forward_port}
    listed=true
    curl -sS --fail -H "X-Kubehenge-Store-Token: ${store_token}" -o "${work}/volume-list" \
        "http://127.0.0.1:${port}/list?prefix=management%2F" || listed=false
    kill "${forward_pid}" 2> /dev/null || true
    wait "${forward_pid}" 2> /dev/null || true
    if [ "${listed}" != true ]; then
        forward_log=$(cat "${work}/store-forward")
        fail "the backup volume's store does not list its objects: ${forward_log}"
    fi
    mapi PATCH "${store_deployment}" "{\"metadata\":{\"annotations\":{\"${store_wake}\":null}}}"
    # The controller looks every minute.
    until_true 180 "the controller putting the backup volume's store back to its idle replicas" store_idle "${idle}"
}
volume_backed_up() {
    expect 200 "the etcd backups" request "${work}/admin.jar" "${ui}/api/appliance/etcd-backups"
    if jq -e '(.volume.error // "") != ""' "${work}/body" > /dev/null; then
        fail_with_body "the backup onto the volume failed"
    fi
    jq -e '.volume.last.name != null and .volume.export.name != null' "${work}/body" > /dev/null
}

step "the appliance's addresses, recorded for the clusters' firewalls"
# one_member_lost: whether etcd has lost one of its three members.
one_member_lost() {
    expect 200 "the management cluster's health" request "${work}/admin.jar" "${ui}/api/setup/health"
    jq -e '.etcd.members == 3 and .etcd.healthy == 2' "${work}/body" > /dev/null
}
addresses_recorded() {
    mapi GET /api/v1/namespaces/kubehenge-system/configmaps/kubehenge-appliance-addresses
    seen=$(jq -r '.data.addresses // "nothing"' "${work}/body")
    jq -e --arg ip "${ip}" '.data.addresses // "" | split(",") | index($ip) != null' "${work}/body" > /dev/null
}
until_true 120 "the appliance's address ${ip} in kubehenge-system/kubehenge-appliance-addresses" addresses_recorded

step "the backup volume: bound, its first snapshot and export, its store asleep or up as its storage needs"
mapi GET /api/v1/namespaces/kubehenge-system/persistentvolumeclaims/kubehenge-backups
body_is '.status.phase == "Bound"' "the claim kubehenge-system/kubehenge-backups is not bound"
backup_pv=$(jq -r .spec.volumeName "${work}/body")
# The first snapshot onto the volume is due at once after the setup, and the appliance looks every minute.
until_true 600 "the first snapshot and export on the backup volume" volume_backed_up
volume_last=$(jq -r .volume.last.name "${work}/body")
volume_export=$(jq -r .volume.export.name "${work}/body")
mapi GET "${store_deployment}"
idle=$(jq -r '.metadata.annotations["kubehenge.dev/idle-replicas"]' "${work}/body")
case "${idle}" in
    1) until_true 600 "the backup volume's store on shared storage, ready" store_ready ;;
    # On a node's own storage the store sleeps between backups, so that its disk is detached.
    0) until_true 120 "the backup volume's store, asleep after the backup" store_idle 0 ;;
    *) fail "the backup volume's store has no idle replicas, but ${idle}" ;;
esac
volume_snapshots
jq -e --arg s "${volume_last}" --arg e "${volume_export}" \
    '[.[].key] | contains(["management/etcd/" + $s, "management/exports/" + $e])' "${work}/volume-list" > /dev/null ||
    fail "the backup volume does not hold ${volume_last} and ${volume_export}"
cli "${admin}" etcd-backups
cli_says true "${volume_last}" "the shell does not show the volume's last snapshot"
cli_says true "${volume_export}" "the shell does not show the volume's last export"

step "the nodes carry the plugin's region and their Proxmox VE node as zone"
mapi GET /api/v1/nodes
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "a node lacks topology.kubernetes.io/region=kubehenge or its Proxmox VE node as zone" \
    --slurpfile s "${settings}" '.items | length > 0 and all(.[]; .metadata.labels["topology.kubernetes.io/region"] == "kubehenge"
        and (.metadata.labels["topology.kubernetes.io/zone"] as $z | $s[0].nodes | index($z) != null))'

if [ -n "${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    # The management nodes' VMs on the Proxmox VE cluster's nodes, by name: node, ID, memory, SMBIOS UUID,
    # MAC addresses and the boot ID its node gives, which a live migration keeps.
    member_facts() {
        in_cluster=$(pvesh get /nodes --output-format json | jq -c '[.[].node]')
        mapi GET /api/v1/nodes
        boots=$(jq -c '[.items[] | {(.metadata.name): .status.nodeInfo.bootID}] | add' "${work}/body")
        pvesh get /cluster/resources --type vm --output-format json |
            jq -c --argjson in "${in_cluster}" '.[] | select((.name // "" | test("-cp-[0-9]+$")) and (.node | IN($in[]))) | {name, vmid, node}' |
            while read -r vm; do
                vm_node=$(printf '%s' "${vm}" | jq -r .node) vm_id=$(printf '%s' "${vm}" | jq -r .vmid)
                config=$(pvesh get "/nodes/${vm_node}/qemu/${vm_id}/config" --output-format json)
                jq -nc --argjson vm "${vm}" --argjson c "${config}" --argjson boots "${boots}" \
                    '$vm + {memory: ($c.memory | tonumber), smbios: $c.smbios1, boot: $boots[$vm.name],
                    macs: [$c | to_entries[] | select(.key | test("^net[0-9]+$")) | .value | capture("=(?<mac>[0-9A-Fa-f:]{17})").mac]}'
            done | jq -sc 'sort_by(.name)'
    }
    # same_vms <facts before> <facts after> <message>: fails with it when a VM changed or restarted between the two.
    same_vms() {
        [ "$1" = "$2" ] || fail "$3 (before $1, after $2)"
    }
    # check_nodes <JSON list>: the check of the settings with those nodes, its answer in $work/body.
    check_nodes() {
        check_body=$(jq -c --argjson n "$1" '{settings: (. + {nodes: $n})}' "${work}/settings.json")
        expect 200 "the check of the nodes $1" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/check" "${check_body}"
    }
    # refuse_nodes <JSON list> <regular expression> <message>: the check refuses those nodes with that error.
    refuse_nodes() {
        check_body=$(jq -c --argjson n "$1" '{settings: (. + {nodes: $n})}' "${work}/settings.json")
        expect 422 "the check of the nodes $1" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/check" "${check_body}"
        # shellcheck disable=SC2016 # jq's variable, not the shell's.
        body_has "$3" --arg e "$2" '.error | test($e)'
    }
    # apply_nodes <JSON list>: applies the settings with those nodes and waits for the job.
    apply_nodes() {
        apply_body=$(jq -c --arg p "${passphrase}" --argjson n "$1" '{passphrase: $p, settings: (. + {nodes: $n})}' "${work}/settings.json")
        expect 202 "applying the nodes $1" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${apply_body}"
        until_true 3600 "the apply of the nodes $1 to end" job_ended
        job_was apply succeeded true
    }
    # members_in <JSON object>: whether the management cluster has three Ready nodes in the zones given by name.
    members_in() {
        mapi GET /api/v1/nodes
        jq -e --argjson z "$1" '.items | length == 3 and all(.[]; any(.status.conditions[]; .type == "Ready" and .status == "True"))
        and ([.[] | .metadata | {(.name): .labels["topology.kubernetes.io/zone"]}] | add) == $z' "${work}/body" > /dev/null
    }
    removed_member() {
        setup_status
        jq -e --arg n "${cp1}" '.managementMembers | any(.name == $n and .removed == true)' "${work}/body" > /dev/null
    }
    pve2_offline() {
        pvesh get /nodes --output-format json | jq -e '.[] | select(.node == "pve2" and .status == "offline")' > /dev/null
    }

    step "a management node moved to the second Proxmox VE node, then replaced after that node left the cluster"
    facts_before=$(member_facts)
    printf '%s\n' "${facts_before}" | jq -e 'length == 3 and all(.[]; .memory == 3584 and .node == "pve" and .boot != null)' > /dev/null ||
        fail "the management VMs are not three, on pve, with 3584 MiB each: ${facts_before}"
    cp0=$(printf '%s' "${facts_before}" | jq -r '.[0].name') cp1=$(printf '%s' "${facts_before}" | jq -r '.[1].name')
    cp2=$(printf '%s' "${facts_before}" | jq -r '.[2].name') old_vmid=$(printf '%s' "${facts_before}" | jq -r '.[1].vmid')
    # The first member holds the backup volume's host, so it never moves.
    refuse_nodes '["pve2","pve","pve"]' "${cp0} stays on pve" "the check lets the first management node move"
    refuse_nodes '["pve2","pve"]' "One management node moves at a time" "the check lets two management nodes move at once"
    check_nodes '["pve","pve2"]'
    body_is '.errors == []' "the check refuses a move of one management node to the second node"
    body_is ".warnings | any(test(\"${cp1} moves to pve2\"))" "the check does not warn that ${cp1} moves to pve2 while running"
    apply_nodes '["pve","pve2"]'
    facts_moved=$(member_facts)
    printf '%s\n' "${facts_moved}" "${facts_before}" | jq -se '.[0] as $a | .[1] as $b |
    $a[1].node == "pve2" and $a[0].node == "pve" and $a[2].node == "pve"
    and all(range(3); ($a[.] | del(.node)) == ($b[.] | del(.node)))' > /dev/null ||
        fail "the move changed more than the node of ${cp1}, or restarted a VM (before ${facts_before}, after ${facts_moved})"
    until_true 600 "the management nodes Ready, ${cp1} in zone pve2" members_in "{\"${cp0}\": \"pve\", \"${cp1}\": \"pve2\", \"${cp2}\": \"pve\"}"
    expect 200 "the management cluster's health after the move" request "${work}/admin.jar" "${ui}/api/setup/health"
    body_is '.etcd.members == 3 and .etcd.healthy == 3' "etcd lost a member in the move"
    apply_nodes '["pve","pve2"]'
    facts_again=$(member_facts)
    same_vms "${facts_moved}" "${facts_again}" "a second apply of the same nodes changed a management VM"

    # pve2 stops without a clean shutdown: its guests and cluster services are killed, and pve drops its
    # traffic. pve alone then keeps the quorum.
    # shellcheck disable=SC2016 # expanded by pve2's shell
    ssh -o BatchMode=yes -o HostKeyAlias=pve2 -o UserKnownHostsFile=/etc/pve/nodes/pve2/ssh_known_hosts root@172.21.99.4 '
        pkill -9 -x kvm || exit 1
        systemctl kill --kill-who=all -s KILL pve-ha-lrm pve-ha-crm pve-cluster corosync
        i=0
        while pgrep -x kvm > /dev/null; do
            i=$((i + 1))
            [ "${i}" -lt 30 ] || exit 1
            sleep 1
        done' || fail "the guests on pve2 were not killed"
    ip route add blackhole 172.21.99.4/32
    # Corosync refuses fewer votes than it counts, so this waits until it drops pve2.
    until_true 120 "pve to keep the quorum alone" pvecm expected 1
    until_true 180 "pve2 to show offline" pve2_offline
    refuse_nodes '["pve"]' "node pve2 is offline" "the check accepts the removal of pve2 while it is only offline"
    expect 200 "the interface while pve2 is offline" request "${work}/admin.jar" "${ui}/api/setup"
    body_is ".managementMembers | all(.name != \"${cp1}\" or .removed != true)" "the interface calls pve2 removed while it is only offline"

    # Kubernetes calls the killed node ready for some 40 seconds, and the check refuses while it does.
    until_true 300 "the management cluster's etcd to show ${cp1} lost" one_member_lost
    pvecm delnode pve2
    until_true 120 "the interface to show ${cp1} on a removed node" removed_member
    check_nodes '["pve"]'
    body_is '.errors == []' "the check refuses the replacement of ${cp1} once pve2 left the cluster"
    body_is ".warnings | any(test(\"${cp1}\"))" "the check does not warn that ${cp1} is made again"
    apply_nodes '["pve"]'
    facts_replaced=$(member_facts)
    printf '%s\n' "${facts_replaced}" "${facts_moved}" | jq -se '.[0] as $a | .[1] as $b |
    ($a | length) == 3 and all($a[]; .node == "pve" and .memory == 3584)
    and $a[0] == $b[0] and $a[2] == $b[2]
    and $a[1].vmid != $b[1].vmid' > /dev/null ||
        fail "the replacement did not keep the other two management VMs or make ${cp1} again on pve (before ${facts_moved}, after ${facts_replaced})"
    until_true 900 "the management nodes Ready, all in zone pve" members_in "{\"${cp0}\": \"pve\", \"${cp1}\": \"pve\", \"${cp2}\": \"pve\"}"
    jq -e --arg n "${cp1}" '.items[] | select(.metadata.name == $n) | .status.addresses[] | select(.type == "InternalIP" and .address == "172.20.99.12")' "${work}/body" > /dev/null ||
        fail "${cp1} does not keep its address"
    expect 200 "the management cluster's health after the replacement" request "${work}/admin.jar" "${ui}/api/setup/health"
    body_is '.etcd.members == 3 and .etcd.healthy == 3' "etcd does not have three healthy members after the replacement"
    facts_replaced=$(member_facts)
    apply_nodes '["pve"]'
    facts_again=$(member_facts)
    same_vms "${facts_replaced}" "${facts_again}" "a second apply after the replacement changed a management VM"
    # What the guide has an administrator remove: Proxmox VE keeps the VM's file for the node that left.
    test -f "/etc/pve/nodes/pve2/qemu-server/${old_vmid}.conf" || fail "the old VM's configuration is not left under pve2"
    rm "/etc/pve/nodes/pve2/qemu-server/${old_vmid}.conf"
    rm -r /etc/pve/nodes/pve2
    ip route del blackhole 172.21.99.4/32
fi

# Nothing here depends on the way out or on a recreation, so the plain lane alone runs it. The dead
# host's lane has replaced a VM already, and its one node left has no memory to spare.
step "a management VM deleted and made again: the backup volume keeps its snapshots"
if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    echo "skipped: the plain appliance lane covers it, and nothing this lane adds changes it"
else
    jq -r '[.[].key | select(startswith("management/etcd/"))] | sort | .[]' "${work}/volume-list" > "${work}/volume-before"
    pvesh get /cluster/resources --type vm --output-format json |
        jq '[.[] | select((.tags // "" | split(";")) as $t | ($t | index("management")) and ($t | index("backups") | not))] | sort_by(.vmid)' > "${work}/management-vms"
    lost=$(jq -r 'last | "\(.node) \(.vmid)"' "${work}/management-vms")
    [ -n "${lost}" ] && [ "${lost}" != "null null" ] || fail "no management node VM to delete"
    lost_node=${lost% *} lost_vmid=${lost#* }
    # The store the step before sent back to sleep may still be detaching its volume.
    until_true 300 "the backup volume's attachment, settled" volume_settled
    lift_management_protection "${lost_node}" "${lost_vmid}"
    pvesh create "/nodes/${lost_node}/qemu/${lost_vmid}/status/stop" > /dev/null
    delete_management_vm "${lost_node}" "${lost_vmid}"
    # Two members left keep etcd's quorum, so an apply makes the VM again and it rejoins. A cluster of
    # fewer nodes lost etcd, which only a recovery from a snapshot brings back.
    management_vms=$(jq length "${work}/management-vms")
    if [ "${management_vms}" -ge 3 ]; then
        expect 202 "applying again after the loss" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${setup}"
        until_true 3600 "the apply after the loss to end" job_ended
        job_was apply succeeded true
    else
        recover_body=$(jq -n --arg p "${passphrase}" '{passphrase: $p}')
        expect 202 "recovering after the loss" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/etcd-backups/recover" "${recover_body}"
        until_true 3600 "the recovery after the loss to end" job_ended
        job_was recover succeeded true
    fi
    volume_snapshots
    jq -r '[.[].key | select(startswith("management/etcd/"))] | sort | .[]' "${work}/volume-list" > "${work}/volume-after"
    # Newer snapshots may join. Every one from before stays.
    if grep -qvxFf "${work}/volume-after" "${work}/volume-before"; then
        diff "${work}/volume-before" "${work}/volume-after" >&2
        fail "the backup volume lost snapshots when a management VM was deleted and made again"
    fi
fi

step "the shared Headlamp behind the interface's sign-in"
# Its service starts on the first request.
until_true 120 "Headlamp's page through the gate" headlamp_serves
expect 200 "Headlamp's configuration" request "${work}/admin.jar" "${headlamp}/config"
body_is 'has("clusters")' "Headlamp's configuration has no clusters"
expect 403 "Headlamp's plugin upload" request "${work}/admin.jar" "${headlamp}/user-plugins/x"

step "the shared Headlamp's actions"
# The settings switch them on; the interface reads that from the chart's ConfigMap every half minute.
until_true 120 "the plugins Headlamp ships in its plugin list" headlamp_offers_actions
expect 200 "the app catalog" request "${work}/admin.jar" "${headlamp}/static-plugins/app-catalog/main.js"
expect 200 "the Prometheus charts" request "${work}/admin.jar" "${headlamp}/static-plugins/prometheus/main.js"
expect 403 "a chart from a path on the appliance" headlamp_post "${work}/admin.jar" \
    "${headlamp}/clusters/clusters.e2e/helm/release/install?namespace=default" \
    '{"name":"x","namespace":"default","chart":"/etc","version":"1","description":"x"}'
expect 403 "a Helm repository over HTTP" headlamp_post "${work}/admin.jar" \
    "${headlamp}/clusters/clusters.e2e/helm/repositories" '{"name":"x","url":"http://charts.example"}'
expect 403 "a port forward" headlamp_post "${work}/admin.jar" \
    "${headlamp}/clusters/clusters.e2e/portforward" '{"namespace":"default","pod":"x","targetPort":"80"}'

step "Headlamp's log out of a cluster through the gate, and opening the cluster again"
# Headlamp's frontend names the cluster in unpadded URL-safe base64 and posts JSON. The gate judges
# a cluster by its pool, which the administrator holds on / whether or not the cluster exists.
logout=${headlamp}/encoded-clusters/$(printf clusters.e2e | base64 -w0 | tr '+/' '-_' | tr -d '=')/clear-token
# The interface's own port is another origin of the same site, which the session cookie reaches.
expect 403 "Headlamp's log out from the interface's origin" request "${work}/admin.jar" \
    -H "Origin: ${ui}" -H 'Content-Type: application/json' -d '{"token":null}' "${logout}"
expect 403 "Headlamp's log out without an origin" request "${work}/admin.jar" \
    -H 'Content-Type: application/json' -d '{"token":null}' "${logout}"
expect 200 "Headlamp's log out" headlamp_post "${work}/admin.jar" "${logout}" '{"token":null}' -D "${work}/headers"
grep -qi '^set-cookie: headlamp-auth-clusterse2e\.0=;' "${work}/headers" ||
    fail "Headlamp's log out did not clear the cluster's token cookie"
expect 403 "Headlamp's log out by GET" request "${work}/admin.jar" "${logout}"
expect 404 "Headlamp's log out of a cluster the user does not see" headlamp_post "${work}/user.jar" "${logout}" '{"token":null}'
expect 303 "opening the cluster from the interface" request "${work}/admin.jar" -D "${work}/headers" \
    "${headlamp}/kubehenge/open/clusters.e2e/pods"
grep -qi '^location: /c/clusters\.e2e/pods' "${work}/headers" ||
    fail "opening the cluster did not lead on to its page in Headlamp"
expect 404 "opening a cluster the user does not see" request "${work}/user.jar" "${headlamp}/kubehenge/open/clusters.e2e"

step "a passphrase required to open the management cluster's state"
# The steps after this one refuse a wrong passphrase until the appliance keeps the key again.
body=$(jq -n --arg p "${passphrase}" '{required: true, newPassphrase: $p}')
expect 200 "requiring a passphrase" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/state-passphrase" "${body}"
if pct exec "${ctid}" -- test -e /var/lib/kubehenge/management/state.key; then
    fail "the appliance still keeps the state's key with a passphrase required"
fi
expect 422 "the admin kubeconfig without the passphrase" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/credential" '{"name": "kubeconfig"}'

if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    step "the interface's refused token replaced from the appliance's shell"
    echo "skipped: the plain appliance lane covers it, and nothing this lane adds changes it"
else
    step "the interface's refused token replaced from the appliance's shell, with the state passphrase"
    # What a token that ran out while the appliance was off is to the cluster: one it refuses.
    pct exec "${ctid}" -- sh -c 'echo expired > /var/lib/kubehenge/interface.token'
    until_true 180 "the interface to say its token is refused" token_refused true
    cli "${admin}" reconnect --passphrase-file /root/e2e-wrong-passphrase
    cli_says false "does not open the management cluster's state" "a wrong passphrase got the interface a new token"
    cli "${admin}" reconnect --passphrase-file /root/e2e-passphrase
    cli_says true "Reconnected to the management cluster" "the interface was not reconnected"
    until_true 60 "the interface to take its new token" token_refused false
    until_true 180 "the interface reading the management cluster again" classes_read
fi

step "the management cluster's etcd, snapshotted into the backup target"
backups=${ui}/api/appliance/etcd-backups
expect 403 "the etcd backups for a user without privileges" request "${work}/user.jar" "${backups}"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
backup_settings='{target: "e2e", everyHours: 6, keep: 2, accessKeyID: $k, secretAccessKey: $s, passphrase: $p}'
body=$(jq -n --arg k "${s3_key}" --arg s "${s3_secret}" --arg p "not-${passphrase}" "${backup_settings}")
expect 403 "setting them up with a wrong passphrase" put "${work}/admin.jar" "${admin_csrf}" "${backups}" "${body}"
body=$(jq -n --arg k "${s3_key}" --arg s "${s3_secret}" --arg p "${passphrase}" "${backup_settings}")
expect 200 "setting them up" put "${work}/admin.jar" "${admin_csrf}" "${backups}" "${body}"
body_is '.settings.target == "e2e" and .keysStored' "the backups are not set up"
# shellcheck disable=SC2310 # its failure is the test's, with a message of its own.
s3 -o /dev/null "${s3_endpoint}/kubehenge-e2e/ci/management/identity.age" ||
    fail "the target holds no key for the snapshots"
# The first is due at once, and the appliance looks every minute.
until_true 300 "the first scheduled snapshot" snapshot_taken ''
first=$(jq -r .last.name "${work}/body")
# shellcheck disable=SC2310 # as above
s3 -o "${work}/snapshot" "${s3_endpoint}/kubehenge-e2e/ci/management/etcd/${first}" ||
    fail "the target does not hold ${first}"
magic=$(head -c 21 "${work}/snapshot")
[ "${magic}" = age-encryption.org/v1 ] || fail "${first} is not encrypted"
expect 202 "a snapshot now" post "${work}/admin.jar" "${admin_csrf}" "${backups}/snapshots" ''
body_is '.taking' "the snapshot asked for is not being taken"
until_true 300 "the snapshot asked for" snapshot_taken "${first}"
second=$(jq -r .last.name "${work}/body")
expect 200 "the snapshots in the target" request "${work}/admin.jar" "${backups}/snapshots"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the target does not list both snapshots" --arg a "${first}" --arg b "${second}" \
    '[.snapshots[].name] == [$b, $a] and (.error // "") == ""'

step "a cluster's spec, written to the backup target with its Secrets sealed and read back"
# Paused from the start, so no VM is made for it. Its addresses are documentation ones. A cluster is
# admitted only with a VM template of its release, which an empty VM with a template's tags stands in for.
talos=$(management_get /api/v1/nodes | jq -r '.items[0].status.nodeInfo.osImage | capture("\\((?<v>v[^)]+)\\)").v')
kubernetes=$(management_get /api/v1/nodes | jq -r '.items[0].status.nodeInfo.kubeletVersion')
spec_vmid=$(pvesh get /cluster/nextid --output-format json | jq -r .)
qm create "${spec_vmid}" --name "kubehenge-talos-${talos}" --pool kubehenge-templates --memory 64 \
    --tags "kubehenge;talos-${talos}" > /dev/null
qm template "${spec_vmid}" > /dev/null
template_offered() {
    mapi GET /apis/cluster.x-k8s.io/v1beta2/namespaces/kubehenge-system/clusterclasses/kubehenge-talos
    seen=$(jq -r '.metadata.annotations["kubehenge.dev/talos-templates"] // ""' "${work}/body")
    [ "${seen}" = "${talos}" ]
}
until_true 600 "the Talos template offered to new clusters" template_offered
spec_marker=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
spec_secrets=/api/v1/namespaces/clusters/secrets
spec_clusters=/apis/cluster.x-k8s.io/v1beta2/namespaces/clusters/clusters
spec_path=${ui}/api/clusters/clusters/e2e-spec
body=$(jq -n --arg m "${spec_marker}" '{apiVersion: "v1", kind: "Secret", type: "kubehenge.dev/user-credential",
    metadata: {name: "e2e-spec.backup", labels: {"kubehenge.dev/user-credential": "backup", "kubehenge.dev/credential-cluster": "e2e-spec"}},
    stringData: {accessKeyID: "e2e", secretAccessKey: $m}}')
mapi POST "${spec_secrets}" "${body}"
body=$(jq --arg t "${talos}" --arg k "${kubernetes}" '{apiVersion: "cluster.x-k8s.io/v1beta2", kind: "Cluster", metadata: {name: "e2e-spec"}, spec: {paused: true, topology: {
    classRef: {name: "kubehenge-talos", namespace: "kubehenge-system"}, version: $k,
    controlPlane: {replicas: 1}, variables: [
        {name: "talosVersion", value: $t},
        {name: "controlPlaneMachine", value: {cores: 4, memoryMiB: 6144}},
        {name: "controlPlaneEndpoint", value: "192.0.2.10"},
        {name: "storage", value: .workloadDatastores[0]},
        {name: "network", value: {bridge: .workloadBridges[0], addresses: ["192.0.2.20-192.0.2.29"], prefix: 24,
            gateway: "192.0.2.1", dnsServers: ["192.0.2.1"]}}]}}}' "${settings}")
mapi POST "${spec_clusters}" "${body}"
# spec_stored: whether the target holds the spec as the interface hands it out now, apart from the
# sealed values, which age encrypts differently each time.
spec_stored() {
    # shellcheck disable=SC2310 # polled with set -e off, so a failed request is only a retry.
    s3 -o "${work}/spec.yaml" "${s3_endpoint}/kubehenge-e2e/ci/clusters/clusters.e2e-spec/cluster.yaml" 2> /dev/null &&
        request "${work}/admin.jar" "${spec_path}/spec" &&
        grep -q '^# Secrets: sealed, [1-9]' "${work}/spec.yaml" &&
        [ "$(grep -v 'kubehenge.dev/sealed-data:' "${work}/spec.yaml")" = "$(grep -v 'kubehenge.dev/sealed-data:' "${work}/body")" ]
}
until_true 300 "the cluster's spec in the target" spec_stored
grep -q 'kubehenge.dev/sealed-data:' "${work}/spec.yaml" || fail "the stored spec holds no sealed values"
encoded=$(printf '%s' "${spec_marker}" | base64)
grep -r -q -F -e "${spec_marker}" -e "${encoded}" "${work}/s3-data" "${work}/spec.yaml" &&
    fail "the target holds the Secret's value unencrypted"
mapi DELETE "${spec_secrets}/e2e-spec.backup"
body=$(jq -n --rawfile s "${work}/spec.yaml" '{spec: $s}')
expect 200 "restoring the Secret from the stored spec" post "${work}/admin.jar" "${admin_csrf}" "${spec_path}/secrets" "${body}"
body_is '.restored == ["e2e-spec.backup"]' "the stored spec did not give the Secret back"
mapi GET "${spec_secrets}/e2e-spec.backup"
body_is ".data.secretAccessKey == \"${encoded}\"" "the restored Secret does not hold the value it had"
mapi PATCH "${spec_clusters}/e2e-spec" '{"metadata":{"annotations":{"kubehenge.dev/allow-deletion":"true"}}}'
mapi DELETE "${spec_clusters}/e2e-spec"
# Cluster API leaves a paused cluster it has seen before in its deletion, and has already let go of any other.
mapi GET "${spec_clusters}?fieldSelector=metadata.name%3De2e-spec"
if jq -e '.items | length > 0' "${work}/body" > /dev/null; then
    mapi PATCH "${spec_clusters}/e2e-spec" '{"spec":{"paused":false}}'
fi
spec_cluster_gone() {
    request "${work}/admin.jar" "${spec_path}"
    got=$(cat "${work}/status")
    [ "${got}" = 404 ]
}
until_true 300 "the cluster gone" spec_cluster_gone
qm destroy "${spec_vmid}" --purge > /dev/null
spec_vmid=

step "the management cluster's etcd restored from the appliance"
# A Secret in the management cluster made after the snapshot, which the restore takes back.
expect 200 "storing the DNS-01 credential" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/credentials/dns01" \
    '{"values":{"token":"e2e"}}'
until_true 30 "the DNS-01 credential stored" dns01_set true
restore=${backups}/snapshots/${second}/restore
body=$(jq -n --arg p "not-${passphrase}" '{passphrase: $p}')
expect 403 "restoring with a wrong passphrase" post "${work}/admin.jar" "${admin_csrf}" "${restore}" "${body}"
refusal=$(jq -r .error "${work}/body")
# From the appliance's shell, refused in the interface's words, and then restored.
cli "${admin}" etcd-backups restore "${second}" --passphrase-file /root/e2e-wrong-passphrase
cli_says false "${refusal}" "the shell's restore with a wrong passphrase was not refused as the interface's"
cli "${admin}" etcd-backups restore "${second}" --passphrase-file /root/e2e-passphrase
cli_says true "Restored from ${second}" "the shell's restore did not end restored"
setup_status
job_was etcd-restore succeeded true
until_true 600 "the management cluster's API as the snapshot left it" dns01_set false
expect 200 "the ClusterClasses after the restore" request "${work}/admin.jar" "${ui}/api/classes"
body_is '[.[].name] | contains(["kubehenge-kubeadm", "kubehenge-rke2", "kubehenge-k3s"])' "the restored management cluster lost its ClusterClasses"

step "the management cluster's etcd backups and the appliance's upgrades from the appliance's shell"
expect 403 "the etcd backups for a user without privileges" request "${work}/user.jar" "${backups}"
refusal=$(jq -r .error "${work}/body")
cli "${user}" etcd-backups
cli_says false "${refusal}" "the shell showed the backups to a user without privileges, or not in the interface's words"
cli "${admin}" etcd-backups -o json
cli_says true '"target":"e2e"' "the shell does not show the backups as set up"
cli "${admin}" etcd-backups snapshots
cli_says true "${second}" "the shell does not list ${second}"
cli "${admin}" etcd-backups take
cli_says true "Taken: " "the shell's snapshot was not taken"
taken=$(sed -n 's/^Taken: //p' "${work}/cli")
until_true 60 "the shell's snapshot in the backups" snapshot_taken "${second}"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the interface does not show the shell's snapshot" --arg n "${taken}" '.last.name == $n'
cli "${admin}" upgrades
cli_says true "${first_version}" "the shell does not show the installed release"

step "automatic upgrades of the management cluster, switched on and off"
# Switched on by the apply, unless an administrator switched them off.
upgrader_is present "the apply made no ${upgrader}"
# Their hour half a day away, so that none starts during the test.
hour=$((($(date -u +%H | sed 's/^0//') + 12) % 24))
body=$(jq -n --argjson h "${hour}" '{policy: "off", hour: $h, timeZone: "UTC"}')
expect 200 "the upgrade hour" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/settings" "${body}"
expect 200 "switching them off" delete "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/management"
body_is '.on | not' "they are still on"
upgrader_is absent "switching them off left ${upgrader}"
# The state requires a passphrase here, so a wrong one is refused.
body=$(jq -n --arg p "not-${passphrase}" '{passphrase: $p}')
expect 403 "switching them on with a wrong passphrase" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/management" "${body}"
upgrader_is absent "a wrong passphrase made ${upgrader}"
# The fifth wrong one within 15 minutes, after which the next try waits.
sleep 3
# Left on, so that removing the management cluster has to take them away.
on=$(jq -n --arg p "${passphrase}" '{passphrase: $p}')
expect 200 "switching them on again" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/management" "${on}"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "they are not on" --arg u "${upgrader}" '.on and .user == $u'
upgrader_is present "switching them on made no ${upgrader}"
# A node VM's start order takes Sys.Modify on /, which must reach nothing below it.
for path in / /nodes; do
    holds=$(pvesh get /access/permissions --userid "${upgrader}" --path "${path}" --output-format json | jq --arg p "${path}" '.[$p] | has("Sys.Modify")')
    [ "${path} ${holds}" = "/ true" ] || [ "${path} ${holds}" = "/nodes false" ] || fail "${upgrader} holds Sys.Modify on ${path}: ${holds}"
done
expect 200 "replacing their token" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/management/token" ''
tokens=$(list 'map(.tokenid) | join(",")' "/access/users/${upgrader}/token")
[ "${tokens}" = "apply-${ctid}-2" ] || fail "${upgrader} does not hold the new token alone: ${tokens}"
# The passphrase sealed, with its key on a volume Proxmox VE's backups leave out.
if pct exec "${ctid}" -- cat /var/lib/kubehenge/unattended.json | grep -qF "${passphrase}"; then
    fail "the appliance keeps the passphrase in the open"
fi
pct exec "${ctid}" -- test -s /var/lib/kubehenge-keys/unattended.key || fail "the appliance keeps no key for what automatic upgrades keep"
pct config "${ctid}" | grep -E '^mp[0-9]+: .*mp=/var/lib/kubehenge-keys(,|$)' | grep -Eq '(,|^)backup=0(,|$)' ||
    fail "the key's volume is not left out of backups"

step "the appliance keeps the state's key again, which the restarts and upgrades below open the state with"
body=$(jq -n --arg p "${passphrase}" '{required: false, passphrase: $p}')
expect 200 "keeping the key again" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/state-passphrase" "${body}"
pct exec "${ctid}" -- test -s /var/lib/kubehenge/management/state.key || fail "the appliance keeps no state key again"

step "a restart of the appliance's service during an apply stops it cleanly, and the next apply goes through"
setup_status
applied=$(jq -c --arg p "${passphrase}" '{passphrase: $p, settings: .settings}' "${work}/body")
expect 202 "starting an apply" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${applied}"
# The container's own shell restarts the service, since an apply that changes nothing ends within seconds.
# shellcheck disable=SC2016 # expanded by the container's shell
pct exec "${ctid}" -- sh -c 'for i in $(seq 1500); do
    for pid in $(pidof tofu); do
        if grep -qzx apply "/proc/${pid}/cmdline" 2> /dev/null; then exec systemctl restart kubehenge.service; fi
    done
    sleep 0.2
done
exit 1' || fail "OpenTofu did not apply within 5 minutes, or the service did not restart during it"
until_true 120 "the interface to answer after the restart" answers
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
setup_status
job_was apply failed true
body_is '.job.error | contains("the appliance'\''s service stopped")' "the apply does not say that the service stopped under it"
expect 202 "the apply after the restart" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup" "${applied}"
until_true 900 "the apply after the restart to end" job_ended
job_was apply succeeded true

step "an upgrade cut off in the middle of its swap is undone before the service starts"
binary_before=$(pct exec "${ctid}" -- sha256sum /usr/local/bin/kubehenge)
pct push "${ctid}" "${newer}" /root/e2e-cut-off.tar.gz
# As a power cut leaves the swap: the old files aside, the new ones in place, the upgrade still
# pending (pkg/appliance/update.go).
# shellcheck disable=SC2016 # expanded by the container's shell
pct exec "${ctid}" -- sh -ec 'systemctl stop kubehenge.service
new=$(mktemp -d -p /var/tmp)
tar -xzf /root/e2e-cut-off.tar.gz -C "${new}" ./bin/kubehenge ./share/kubehenge
aside=/usr/local/share/.kubehenge-rollback
mkdir -m 700 "${aside}"
cp -p /usr/local/bin/kubehenge "${aside}/kubehenge"
printf "{\"from\":\"%s\",\"to\":\"%s\"}" "$1" "$2" > "${aside}/pending.json"
mv /usr/local/share/kubehenge "${aside}/share"
mv "${new}/share/kubehenge" /usr/local/share/kubehenge
install -m 755 "${new}/bin/kubehenge" /usr/local/bin/kubehenge
rm -rf "${new}" /root/e2e-cut-off.tar.gz
# The start that undoes the swap fails once, and systemd starts the service again.
systemctl start kubehenge.service || true' sh "${first_version}" "${newer_version}"
until_true 120 "the interface to answer after the cut off upgrade" answers
runs "${first_version}"
binary_after=$(pct exec "${ctid}" -- sha256sum /usr/local/bin/kubehenge)
[ "${binary_after}" = "${binary_before}" ] || fail "the start after the cut off upgrade did not put the old binary back"
pct exec "${ctid}" -- test ! -e /usr/local/share/.kubehenge-rollback || fail "the undone upgrade left its files aside"
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
expect 200 "the upgrades after the cut off one" request "${work}/admin.jar" "${ui}/api/appliance/upgrades"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the interface does not say the cut off upgrade was rolled back" --arg old "${first_version}" --arg new "${newer_version}" \
    '.version == $old and .status.state == "failed" and .status.rolledBack and
     (.status.error | contains("the appliance stopped during the upgrade to \($new)"))'

step "the appliance's updater: a release that does not start rolled back, then one that does"
# The appliance trusts the S3 store's CA and reads the test's index; the restart applies both.
pct push "${ctid}" "${work}/s3/ca.crt" /usr/local/share/ca-certificates/kubehenge-e2e-s3.crt --perms 0644
# shellcheck disable=SC2016 # expanded by the container's shell
pct exec "${ctid}" -- sh -c 'update-ca-certificates > /dev/null && echo "KUBEHENGE_RELEASE_INDEX=$1" >> /etc/kubehenge/appliance.env &&
    systemctl restart kubehenge.service' sh "${releases}/index.json"
until_true 120 "the interface to answer again" answers
until_true 60 "the upgrades as the interface shows them" upgrade_status
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the interface does not offer the index's releases" --arg n "${newer_version}" --arg b "${broken_version}" \
    '.available == [$n, $b] and (.error // "") == ""'
# The index marks neither release as one that rebuilds no machine, so keeping machines takes none.
# The hour is half a day away, so that nothing starts, and off again afterwards.
hour=$((($(date -u +%H | sed 's/^0//') + 12) % 24))
body=$(jq -n --argjson h "${hour}" '{policy: "keep-machines", hour: $h, timeZone: "UTC"}')
expect 200 "upgrades that rebuild no machine" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/settings" "${body}"
until_true 60 "the upgrades as the interface shows them" upgrade_status
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the interface does not say which release waits" --arg b "${broken_version}" '.rebuilds == $b'
cli "${admin}" upgrades
cli_says true "may rebuild cluster machines" "the shell does not say why a release waits"
body=$(printf '%s' "${body}" | jq '.policy = "off"')
expect 200 "upgrades off again" put "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades/settings" "${body}"
expect 202 "the upgrade to the release that does not start" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/upgrades" \
    "{\"version\":\"${broken_version}\"}"
until_true 600 "the updater to end the upgrade to ${broken_version}" updater_done "${broken_version}"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the updater did not roll back to ${first_version}, saying why" --arg old "${first_version}" \
    '.status.state == "failed" and .status.rolledBack and .version == $old and
     (.status.error | test("did not start: the interface .*did not answer within .*; rolled back to \($old)$"))'
runs "${first_version}"
cli "${admin}" upgrades
cli_says true "rolled back to ${first_version}" "the shell does not say the upgrade was rolled back"
cli_says true "Reason" "the shell does not say why the upgrade was rolled back"
cli "${admin}" upgrade "${newer_version}"
cli_says true "Upgrading to ${newer_version}" "the shell did not ask for the upgrade to ${newer_version}"
until_true 600 "the updater to end the upgrade to ${newer_version}" updater_done "${newer_version}"
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the updater did not upgrade to ${newer_version}" --arg v "${newer_version}" \
    '.status.state == "succeeded" and .version == $v and (.status.rolledBack | not)'
runs "${newer_version}"

# followed <release>: whether the management cluster's upgrade to <release> has ended, failing at once
# when an automatic one failed.
followed() {
    setup_status
    if jq -e '.job.kind == "apply" and .job.automatic and .job.state == "failed"' "${work}/body" > /dev/null; then
        job_was apply succeeded true
    fi
    jq -e --arg new "$1" '.job.state != "running" and .upgrade.applied == $new' "${work}/body" > /dev/null
}
# Automatic upgrades start the management cluster's upgrade to ${newer_version} within a minute of the
# updater's, and install.sh --upgrade refuses while that holds the appliance.
until_true 3600 "the management cluster to follow to ${newer_version}" followed "${newer_version}"

# The appliance's last upgrade finds a management node without its VM, which the automatic upgrade of
# the management cluster makes again first. The plain lane alone, as above.
node_deleted=
if [ -z "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ] && [ "${management_vms}" -ge 3 ]; then
    step "a management node's VM deleted before the appliance's last upgrade"
    pvesh get /cluster/resources --type vm --output-format json |
        jq -r '[.[] | select((.tags // "" | split(";")) as $t | ($t | index("management")) and ($t | index("backups") | not))] |
            sort_by(.vmid) | last | "\(.node) \(.vmid)"' > "${work}/lost-node"
    read -r lost_node lost_vmid < "${work}/lost-node"
    until_true 300 "the backup volume's attachment, settled" volume_settled
    lift_management_protection "${lost_node}" "${lost_vmid}"
    pvesh create "/nodes/${lost_node}/qemu/${lost_vmid}/status/stop" > /dev/null
    delete_management_vm "${lost_node}" "${lost_vmid}"
    until_true 300 "the management cluster's etcd to show the member lost" one_member_lost
    node_deleted=1
fi

step "install.sh --upgrade: a release that does not start rolled back, then one that does, with the management cluster up"
upgrade_rolled_back "${broken}" "${newer_version}"
upgrade "${newest}"
if [ "${upgraded}" -ne 0 ]; then
    cat "${work}/upgrade.log" >&2
    fail "install.sh --upgrade failed"
fi
version=${newest_version}
runs "${version}"
sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
until_true 120 "the interface to find the management cluster again" ready_again
upgrade_refused "${release}" 'newer than'

step "the management cluster's upgrade follows the appliance's on its own"
# Automatic upgrades are on, so the upgrader starts it once the appliance's checks end. An earlier
# follow to an intermediate release may still run, which the wait outlasts.
until_true 3600 "the management cluster to follow to ${version}" followed "${version}"
job_was apply succeeded true
# shellcheck disable=SC2016 # jq's variables, not the shell's.
body_has "the upgrader did not start the management cluster's upgrade" --arg u "${upgrader}" '.job.automatic and .job.user == $u'
if [ -n "${node_deleted}" ]; then
    expect 200 "the management cluster's health after the upgrade" request "${work}/admin.jar" "${ui}/api/setup/health"
    body_is '.etcd.members == 3 and .etcd.healthy == 3' "the upgrade did not make the deleted management node again"
fi
# The apply made the snapshots' talosconfig again, which takes one still. It is the snapshot the
# recreation below starts from, since the target keeps only the newest two and the steps since
# second took more.
expect 200 "the etcd backups before the snapshot" request "${work}/admin.jar" "${ui}/api/appliance/etcd-backups"
before=$(jq -r '.last.name // ""' "${work}/body")
expect 202 "a snapshot after the upgrade" post "${work}/admin.jar" "${admin_csrf}" "${backups}/snapshots" ''
until_true 300 "the snapshot after the upgrade" snapshot_taken "${before}"
latest=$(jq -r .last.name "${work}/body")

# lose_management_vms: deletes every management node VM, as a lost host or storage would. The
# backup volume's VM stays.
lose_management_vms() {
    pvesh get /cluster/resources --type vm --output-format json |
        jq -r '.[] | select((.tags // "" | split(";")) as $t | ($t | index("management")) and ($t | index("backups") | not)) | "\(.node) \(.vmid)"' \
            > "${work}/lost"
    [ -s "${work}/lost" ] || fail "no management node VM to delete"
    # Before the first VM goes, while the management cluster still answers.
    until_true 300 "the backup volume's attachment, settled" volume_settled
    while read -r lost_node lost_vmid; do
        lift_management_protection "${lost_node}" "${lost_vmid}"
        pvesh create "/nodes/${lost_node}/qemu/${lost_vmid}/status/stop" > /dev/null
        delete_management_vm "${lost_node}" "${lost_vmid}"
    done < "${work}/lost"
}
# management_back: the recreated management cluster answers with its nodes Ready and Kubehenge's
# objects as the snapshot held them.
management_back() {
    expect 200 "the ClusterClasses after the recreation" request "${work}/admin.jar" "${ui}/api/classes"
    body_is '[.[].name] | contains(["kubehenge-kubeadm", "kubehenge-rke2", "kubehenge-k3s"])' "the recreated management cluster lost its ClusterClasses"
    until_true 600 "the recreated management nodes Ready" management_nodes_ready
    until_true 600 "the Kubehenge Deployments ready after the recreation" management_deployments_ready
}
# The restored API answers before the nodes' kubelets have reported again.
management_nodes_ready() {
    mapi GET /api/v1/nodes
    seen=$(head -c 300 "${work}/body")
    jq -e '.items | length > 0 and all(.[]; any(.status.conditions[]; .type == "Ready" and .status == "True"))' "${work}/body" > /dev/null
}
management_deployments_ready() {
    mapi GET /apis/apps/v1/namespaces/kubehenge-system/deployments
    seen=$(head -c 300 "${work}/body")
    jq -e '.items | length > 0 and all(.[]; (.status.readyReplicas // 0) >= (.spec.replicas // 1))' "${work}/body" > /dev/null
}
recreate_body=$(jq -n --arg p "${passphrase}" '{passphrase: $p}')
case "${KUBEHENGE_E2E_RECREATE:-}" in
    bucket)
        step "the management cluster recreated from the bucket's snapshot, all its VMs lost"
        lose_management_vms
        expect 202 "recreating from ${latest}" post "${work}/admin.jar" "${admin_csrf}" "${backups}/snapshots/${latest}/recreate" "${recreate_body}"
        until_true 3600 "the recreation to end" job_ended
        job_was recreate succeeded true
        management_back
        ;;
    volume)
        step "the management cluster recovered from the backup volume, all its VMs lost"
        lose_management_vms
        expect 202 "recovering from the appliance's own backups" post "${work}/admin.jar" "${admin_csrf}" "${backups}/recover" "${recreate_body}"
        until_true 3600 "the recovery to end" job_ended
        job_was recover succeeded true
        management_back
        ;;
    '') ;;
    *) fail "KUBEHENGE_E2E_RECREATE is bucket or volume, not ${KUBEHENGE_E2E_RECREATE}" ;;
esac
# The recreation lanes delete the backup volume with the cluster, which lifts its protection
# through the module. The others keep it, which takes it out of the module's state.
remove_backups=false
[ -z "${KUBEHENGE_E2E_RECREATE:-}" ] || remove_backups=true

# shellcheck source=sign-in-and-notify.sh
. "${here}/sign-in-and-notify.sh"
# shellcheck source=appliance-care.sh
. "${here}/appliance-care.sh"

sign_in "${work}/admin.jar" "${admin}"
admin_csrf=${csrf}
interface_checks
# Before anything is torn down, so a lane that passes is scanned as fully as one that fails.
scan_cluster management scan_get_admin
# Before the reboot below too, should the journal not survive it.
scan_journal "${ctid}"
scan_report "$(basename "$0" .sh)"

step "the appliance's backup job, added again through the interface"
appliance_jobs='.[] | select(.comment == "Kubehenge appliance")'
for job in $(list "${appliance_jobs} | .id" /cluster/backup); do
    pvesh delete "/cluster/backup/${job}"
done
expect 204 "adding the backup job" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/backup-job" ''
job=$(list "${appliance_jobs} | \"\(.id) \(.vmid) \(.schedule)\"" /cluster/backup)
[ "${job#* }" = "${ctid} 02:30" ] || fail "Proxmox VE has no backup job of the appliance as added: ${job}"
pvesh delete "/cluster/backup/${job%% *}"

step "remove the management cluster from the interface"
body=$(jq -n --arg p "${passphrase}" '{passphrase: $p, confirm: "delete"}')
expect 422 "a removal without the word remove" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/remove" "${body}"
body=$(jq -n --arg p "${passphrase}" --argjson r "${remove_backups}" '{passphrase: $p, confirm: "remove", removeBackups: $r}')
expect 202 "the removal" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/setup/remove" "${body}"
until_true 3600 "the removal to end" job_ended
job_was remove succeeded false
expect 200 "the etcd backups after the removal" request "${work}/admin.jar" "${backups}"
body_is '.settings == null and (.keysStored | not)' "the removed management cluster's etcd backups are still set up"
body_is '.volume == null' "the removed management cluster's backup volume is still backed up onto"
kept=$(pvesh get /cluster/resources --type vm --output-format json |
    jq -r '[.[] | select((.tags // "" | split(";")) | index("backups"))] | if length == 1 then "\(.[0].node) \(.[0].vmid)" else "" end')
if [ "${remove_backups}" = true ]; then
    # Deleted with it: "Proxmox VE as it was" below finds anything left.
    [ -z "${kept}" ] || fail "the removal kept the backup volume's VM it was asked to delete"
else
    # Kept: its VM left the state and stays, protected, until deleted by hand as the docs say.
    [ -n "${kept}" ] || fail "the removal did not keep the backup volume's VM"
    kept_node=${kept% *} kept_vmid=${kept#* }
    pvesh get "/nodes/${kept_node}/qemu/${kept_vmid}/config" --output-format json | jq -e '.protection == 1' > /dev/null ||
        fail "the kept backup volume's VM is not protected"
    pvesh set "/nodes/${kept_node}/qemu/${kept_vmid}/config" --protection 0
    pvesh delete "/nodes/${kept_node}/qemu/${kept_vmid}" --purge 1 > /dev/null
fi

# announcements <seconds> <count> <command...>: runs the command while tcpdump watches the node's bridge
# for gratuitous ARP frames for the appliance's address, and prints how many it saw, up to the count
# and within the seconds. The appliance sends three, so the count tells them from the one or two a
# container's own network setup may send.
announcements() {
    capture_seconds=$1 capture_count=$2
    shift 2
    : > "${work}/capture"
    timeout "${capture_seconds}" tcpdump -l -n -c "${capture_count}" -i "${KUBEHENGE_E2E_BRIDGE:-vmbr0}" \
        "arp and ether src ${appliance_mac} and arp[14:4] = arp[24:4] and arp host ${ip}" > "${work}/capture" 2> "${work}/capture.err" &
    capture_pid=$!
    until_true 10 "tcpdump to listen" grep -q listening "${work}/capture.err"
    "$@"
    wait "${capture_pid}" || true
    grep -c "Request who-has ${ip} tell ${ip}" "${work}/capture" || true
}

# answers: whether the appliance's interface answers within 5 seconds.
answers() {
    curl -sS -o /dev/null --max-time 5 --cacert "${ca}" "${ui}/api/realms" 2> /dev/null
}

# reboot_until_answering: reboots the appliance's container and waits up to 90 seconds for its interface.
reboot_until_answering() {
    pct reboot "${ctid}"
    until_true 90 "the appliance to answer after its container rebooted" answers
}

step "the appliance announces its address to the network after its service restarts and after its container reboots"
appliance_mac=$(pct config "${ctid}" | sed -n 's/^net0:.*hwaddr=\([0-9A-Fa-f:]*\).*/\1/p')
[ -n "${appliance_mac}" ] || fail "the container's configuration has no hardware address for net0"
command -v tcpdump > /dev/null || fail "the node has no tcpdump to capture the appliance's announcements with"
seen=$(announcements 20 3 pct exec "${ctid}" -- systemctl restart kubehenge.service)
[ "${seen}" -ge 3 ] || fail "the appliance sent ${seen} gratuitous ARP frames for ${ip} within 20 seconds of its service restarting, not 3"
seen=$(announcements 120 3 reboot_until_answering)
[ "${seen}" -ge 3 ] || fail "the appliance sent ${seen} gratuitous ARP frames for ${ip} within 120 seconds of its container rebooting, not 3"

key_before=$(pct exec "${ctid}" -- sha256sum /var/lib/kubehenge-keys/sessions.key)

scan_journal "${ctid}"
scan_report "$(basename "$0" .sh)"

step "remove the appliance"
pct config "${ctid}" | grep -qx 'protection: 1' || fail "the installer left the appliance unprotected"
pct stop "${ctid}"
if pct destroy "${ctid}" --purge > /dev/null 2>&1; then
    fail "Proxmox VE destroyed the protected appliance"
fi
pct set "${ctid}" --protection 0

step "the appliance restored from a backup of its container, which leaves its key volume out"
if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    echo "skipped: the plain appliance lane covers it, and nothing this lane adds changes it"
else
    keys=/var/lib/kubehenge-keys
    backup_storage=$(list '.[] | select(.active == 1) | .storage' "/nodes/${node}/storage" --enabled 1 --content backup | head -n 1)
    vzdump "${ctid}" --storage "${backup_storage}" --mode stop --compress zstd > "${work}/vzdump.log" 2>&1 || {
        cat "${work}/vzdump.log" >&2
        fail "vzdump of the appliance failed"
    }
    backup=$(list '.[] | .volid' "/nodes/${node}/storage/${backup_storage}/content" --content backup --vmid "${ctid}" | sort | tail -n 1)
    rootfs_storage=$(pct config "${ctid}" | sed -n 's/^rootfs: \([^:]*\):.*/\1/p')
    pct restore "${ctid}" "${backup}" --force 1 --storage "${rootfs_storage}"
    pct start "${ctid}"
    until_true 120 "the restored appliance's interface to answer" answers
    sign_in "${work}/admin.jar" "${admin}"
    owners=$(pct exec "${ctid}" -- stat -c '%n %U:%G %a' "${keys}" "${keys}/sessions.key")
    want="${keys} kubehenge:kubehenge 700
${keys}/sessions.key kubehenge:kubehenge 600"
    [ "${owners}" = "${want}" ] || fail "after the restore the key directory holds: ${owners}"
    key_after=$(pct exec "${ctid}" -- sha256sum "${keys}/sessions.key")
    [ "${key_after}" != "${key_before}" ] || fail "the backup kept the key of sessions, which it must leave out"
    pct exec "${ctid}" -- systemctl restart kubehenge.service
    until_true 90 "the restored appliance to answer after its service restarted" answers
    expect 200 "the session kept under the new key" request "${work}/admin.jar" "${ui}/api/session"
    scan_journal "${ctid}"
    scan_report "$(basename "$0" .sh)"
    pct stop "${ctid}"
fi

pct destroy "${ctid}" --purge
delete_backups "${ctid}"

step "Proxmox VE as it was"
inventory > "${work}/after"
if ! diff "${work}/before" "${work}/after" >&2; then
    fail "Proxmox VE is not left as it was (< before the test, > after it)"
fi

printf '\nPASS\n'
