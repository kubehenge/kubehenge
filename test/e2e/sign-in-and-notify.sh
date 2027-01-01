#!/bin/sh
# Signing in, the notification targets and the set-up page's pickers, each checked on what it did.
# The appliance lane sources this file once its management cluster runs.

# shellcheck disable=SC2154,SC2016,SC2034 # the lane's variables, jq's, and what the lane's helpers read.

if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    step "sign-in, notifications and pickers: skipped, the plain appliance lane covers them"
    return 0
fi

# inside <arguments...>: the kubehenge command in the appliance with a login file of its own, its
# output in $work/cli and whether it succeeded in $cli_ok.
inside() {
    cli_ok=true
    pct exec "${ctid}" -- env KUBEHENGE_LOGIN_FILE=/root/e2e-login.json kubehenge "$@" \
        > "${work}/cli" 2>&1 < /dev/null || cli_ok=false
}

# login <arguments...>: inside's login to the appliance's own interface.
login() {
    inside login https://127.0.0.1 --ca /etc/kubehenge/tls.crt "$@"
}

# listen <socat address>: runs a listener on the node that files each message it takes.
listen() {
    socat "$1,bind=${KUBEHENGE_E2E_S3_ADDRESS},reuseaddr,fork" "EXEC:sh ${work}/notify/listen.sh $2 ${work}/notify" &
    notify_pids="${notify_pids} $!"
}

# listens <port>: whether something on the node listens there.
listens() {
    ss -Hltn "sport = :$1" | grep -q .
}

step "notifications: a webhook, ntfy and email take a test message"
mkdir "${work}/notify"
cat > "${work}/notify/listen.sh" << 'EOF'
kind=$1 cr=$(printf '\r')
next() {
    IFS= read -r line || return 1
    line=${line%"$cr"}
}
if [ "$kind" = email ]; then
    printf '220 e2e\r\n'
    while next; do
        case $line in
            DATA*)
                printf '354 go on\r\n'
                while next && [ "$line" != . ]; do printf '%s\n' "$line"; done > "$2/part.$$"
                mv "$2/part.$$" "$2/email.$$"
                printf '250 taken\r\n'
                ;;
            QUIT*)
                printf '221 bye\r\n'
                exit
                ;;
            *) printf '250 ok\r\n' ;;
        esac
    done
    exit
fi
length=0
while next && [ -n "$line" ]; do
    case $line in
        Content-Length:*) length=${line#*: } ;;
    esac
    [ "$kind" = webhook ] || printf '%s\n' "$line"
done > "$2/part.$$"
head -c "$length" >> "$2/part.$$"
mv "$2/part.$$" "$2/$kind.$$"
printf 'HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n'
EOF
listen TCP-LISTEN:18081 webhook
listen TCP-LISTEN:18082 ntfy
# Port 465 is TLS from the first byte, with the certificate of the test's own CA.
listen "OPENSSL-LISTEN:465,cert=${work}/s3/tls.crt,key=${work}/s3/tls.key,verify=0" email
for port in 18081 18082 465; do
    until_true 10 "a listener on port ${port}" listens "${port}"
done
notify_ca=/usr/local/share/ca-certificates/kubehenge-e2e-notify.crt
pct push "${ctid}" "${work}/s3/ca.crt" "${notify_ca}" --perms 0644
pct exec "${ctid}" -- sh -c 'update-ca-certificates > /dev/null && systemctl restart kubehenge.service'
until_true 120 "the interface to answer again" answers
ntfy_token=tk_$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')
printf '%s\n' "${ntfy_token}" > "${work}/notify/token"
pct push "${ctid}" "${work}/notify/token" /root/e2e-ntfy-token --perms 0600
cli "${admin}" notifications set webhook --url "http://${KUBEHENGE_E2E_S3_ADDRESS}:18081/hook"
cli_says true "Webhook is set" "setting the webhook"
cli "${admin}" notifications set ntfy --url "http://${KUBEHENGE_E2E_S3_ADDRESS}:18082/topic" --token-file /root/e2e-ntfy-token
cli_says true "ntfy is set" "setting ntfy"
cli "${admin}" notifications set email --server "${KUBEHENGE_E2E_S3_ADDRESS}:465" --from e2e@example.com --to to@example.com
cli_says true "Email is set" "setting email"
# A paused Deployment never gets a pod: not ready, with nothing for the log scan to find.
event=kubehenge-e2e-notify
mapi POST /apis/apps/v1/namespaces/default/deployments "$(jq -n --arg n "${event}" '{apiVersion: "apps/v1",
    kind: "Deployment", metadata: {name: $n}, spec: {replicas: 1, paused: true, selector: {matchLabels: {app: $n}},
    template: {metadata: {labels: {app: $n}}, spec: {containers: [{name: "never", image: "never-pulled"}]}}}}')"
cli "${admin}" notifications test
cli_says true "Kubehenge test" "the test message"

# mail_text: the mails taken, their quoted-printable text decoded.
mail_text() {
    cat "${work}"/notify/email.* | perl -MMIME::QuotedPrint -0777 -pe '$_ = decode_qp($_)'
}

jq -se --arg t "Sent by ${admin}." 'any(.title == "Kubehenge test" and .text == $t)' "${work}"/notify/webhook.* > /dev/null ||
    fail "the webhook did not take the test message"
for want in "Title: Kubehenge test" "Authorization: Bearer ${ntfy_token}" "Sent by ${admin}."; do
    grep -qF -- "${want}" "${work}"/notify/ntfy.* || fail "ntfy's test message lacks ${want%% tk_*}"
done
for want in "Subject: Kubehenge test" "To: to@example.com" "Sent by ${admin}."; do
    mail_text | grep -qF -- "${want}" || fail "the test mail lacks ${want}"
done
# A server without STARTTLS takes mail only with --unencrypted.
listen TCP-LISTEN:1025 email
until_true 10 "a listener on port 1025" listens 1025
rm "${work}"/notify/email.*
cli "${admin}" notifications set email --server "${KUBEHENGE_E2E_S3_ADDRESS}:1025" --from e2e@example.com --to to@example.com
cli "${admin}" notifications test
cli_says false "Allow unencrypted" "refusing a mail server without STARTTLS"
cli "${admin}" notifications set email --server "${KUBEHENGE_E2E_S3_ADDRESS}:1025" --from e2e@example.com --to to@example.com --unencrypted
cli "${admin}" notifications test
cli_says true "Kubehenge test" "the unencrypted test message"
mail_text | grep -qF -- "Subject: Kubehenge test" || fail "no test mail arrived unencrypted"

step "sign-in with a second factor and with an API token, sign-out, the realms"
totp_user=kubehenge-e2e-totp@pve
until [ $(($(date +%s) % 30)) -lt 15 ]; do sleep 1; done
pvesh create /access/users --userid "${totp_user}" --password "${password}" > /dev/null
head -c 20 /dev/urandom > "${work}/totp"
totp_hex=$(od -An -tx1 "${work}/totp" | tr -d ' \n')

# totp <steps from now>: the user's code for that 30 second step.
totp() {
    perl -MDigest::SHA=hmac_sha1 -e '$h = hmac_sha1(pack("Q>", int(time / 30) + $ARGV[1]), pack("H*", $ARGV[0]));
        printf "%06d\n", (unpack("N", substr($h, ord(substr($h, 19)) & 15, 4)) & 0x7fffffff) % 1000000' "${totp_hex}" "$1"
}

# The step before, so the sign-in's code is a later one than any Proxmox VE has seen.
pvesh create "/access/tfa/${totp_user}" --type totp --value "$(totp -1)" --description e2e \
    --totp "otpauth://totp/e2e?secret=$(base32 "${work}/totp")&issuer=e2e" > /dev/null
login --user "${totp_user}" --password-file /root/e2e-password
cli_says false "has a second factor: give --totp" "signing in without the second factor"
login --user "${totp_user}" --password-file /root/e2e-password --totp "$(totp 0)"
cli_says true "as ${totp_user}" "signing in with the second factor"
cookie=$(pct exec "${ctid}" -- cat /root/e2e-login.json | jq -r '"\(.cookie)=\(.value)"')
expect 200 "the session" request "${work}/none.jar" -H "Cookie: ${cookie}" "${ui}/api/session"
body_has "the session is not the second factor's user" --arg u "${totp_user}" '.user == $u'
inside logout
cli_says true "Signed out" "signing out"
expect 401 "the session after signing out" request "${work}/none.jar" -H "Cookie: ${cookie}" "${ui}/api/session"
pct exec "${ctid}" -- test ! -e /root/e2e-login.json || fail "signing out left the login file"
pvesh delete "/access/users/${totp_user}" > /dev/null

token=$(pveum user token add "${admin}" e2e --privsep 0 --output-format json | jq -r .value)
printf '%s!e2e=%s\n' "${admin}" "${token}" > "${work}/token"
pct push "${ctid}" "${work}/token" /root/e2e-token --perms 0600
login --token-file /root/e2e-token
cli_says true "as ${admin}" "signing in with an API token"
inside appliance notifications list
cli_says true "set by" "reading the targets as an API token"
inside logout
cli_says true "Signed out" "signing the token out"
printf '%s!e2e=wrong\n' "${admin}" > "${work}/token"
pct push "${ctid}" "${work}/token" /root/e2e-token --perms 0600
login --token-file /root/e2e-token
cli_says false "Proxmox VE refused the API token" "signing in with a wrong token secret"
pveum user token remove "${admin}" e2e > /dev/null
pct exec "${ctid}" -- rm /root/e2e-token /root/e2e-ntfy-token

expect 200 "the realms" request "${work}/none.jar" "${ui}/api/realms"
realms=$(list '[.[] | [.realm, .type, (.default // 0) != 0]] | sort' /access/domains)
body_has "the realms are not Proxmox VE's" --argjson want "${realms}" \
    '[.[] | [.realm, .type, .default == true]] | sort == $want'

step "the set-up page's pickers show what Proxmox VE has"
sign_in "${work}/admin.jar" "${admin}"

# picker <path> <jq filter> <jq filter of pvesh's answer> <pvesh get args...>: the interface's GET
# of the path holds what Proxmox VE says, each as its filter reads it.
picker() {
    path=$1 ours=$2 theirs=$3
    shift 3
    said=$(list "${theirs}" "$@")
    expect 200 "${path}" request "${work}/admin.jar" "${ui}${path}"
    body_has "${path} is not what Proxmox VE says: ${said}" --argjson said "${said}" "(${ours}) == \$said"
}

picker /api/proxmox/storages \
    "[.[] | select(.node == \"${node}\") | [.storage, (.content | sort), .usable]] | sort" \
    '[.[] | (.content / ",") as $c | [.storage, ($c | sort), any($c[]; . == "images")]] | sort' \
    "/nodes/${node}/storage" --enabled 1
picker /api/proxmox/nodes '[.[] | [.node, .online]] | sort' '[.[] | [.node, .status == "online"]] | sort' /nodes
picker "/api/proxmox/nodes/${node}/bridges" \
    '[.[] | select((.zone // "") == "") | [.bridge, .cidr // "", .gateway // ""]] | sort' \
    '[.[] | select(.type == "bridge" or .type == "OVSBridge") | [.iface, .cidr // "", .gateway // ""]] | sort' \
    "/nodes/${node}/network"
picker "/api/proxmox/nodes/${node}/dns" '[.servers, .search]' \
    '[[.dns1, .dns2, .dns3 | select(. != null and . != "")], .search // ""]' "/nodes/${node}/dns"
picker "/api/proxmox/nodes/${node}/timezone" .timeZone '.timezone | tojson' "/nodes/${node}/time"
zone=$(jq -c . "${work}/body")
expect 200 "the node's time zone as the site's" post "${work}/admin.jar" "${csrf}" "${ui}/api/setup/time-zone" "${zone}"
expect 422 "a time zone that does not exist" post "${work}/admin.jar" "${csrf}" "${ui}/api/setup/time-zone" \
    '{"timeZone": "Mars/Olympus"}'
vmids=$(list '[.[].vmid]' /cluster/resources --type vm)
expect 200 "the free VM ID range" request "${work}/admin.jar" "${ui}/api/setup/vm-id-range"
body_has "the VM ID range offered is missing or holds a VM's ID" --argjson used "${vmids}" \
    '(.range | split("-") | map(tonumber)) as [$from, $to] | all($used[]; . < $from or . > $to)'

step "an event reaches the webhook, ntfy and email, told after it held five minutes"
# told: whether each target took the event, on its own or among several.
told() {
    seen="webhook $(find "${work}/notify" -name 'webhook.*' | wc -l), ntfy $(find "${work}/notify" -name 'ntfy.*' | wc -l) messages"
    jq -se --arg t "${event} not ready" 'any((.title == $t and (.text | startswith("0 of 1 replicas ready in default.")))
        or (.text | contains($t)))' "${work}"/notify/webhook.* > /dev/null &&
        grep -qF -- "${event} not ready" "${work}"/notify/ntfy.* &&
        mail_text | grep -qF -- "${event} not ready"
}
until_true 480 "the event at every target" told
# The targets go first, so that none is told the Deployment has gone.
for target in webhook ntfy email; do
    cli "${admin}" notifications delete "${target}"
    cli_says true "is deleted" "deleting the ${target} target"
done
mapi DELETE "/apis/apps/v1/namespaces/default/deployments/${event}"
pct exec "${ctid}" -- sh -c "rm ${notify_ca} && update-ca-certificates --fresh > /dev/null"
# shellcheck disable=SC2086 # a list of process IDs.
kill ${notify_pids}
notify_pids=''
