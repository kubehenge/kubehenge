#!/bin/sh
# AI assistants on the appliance. A key reads and is stopped. The command line connects through the
# browser sign-in, silences a machine, takes an etcd snapshot and asks to delete the lane's cluster,
# which the administrator approves. A lane sources this file after common.sh.

# shellcheck disable=SC2154,SC2016 # the lane's variables, and jq's.

# mcp <header> <method> <params JSON>: one JSON-RPC call to /mcp with the header curl's -H takes, the
# answer in $work/body, its status in $work/status and its headers in $work/headers.
mcp() {
    message=$(jq -cn --arg m "$2" --argjson p "$3" '{jsonrpc: "2.0", id: 1, method: $m, params: $p}')
    request "${work}/assistant.jar" -D "${work}/headers" -H "$1" -H 'Content-Type: application/json' \
        -H 'Accept: application/json, text/event-stream' -H 'Mcp-Protocol-Version: 2025-11-25' -d "${message}" "${ui}/mcp"
}

# cli <argument...>: the command line under test on this node, as on a computer that does not trust
# the appliance's certificate, with its connections in $work/bridge.
cli() {
    env SSL_CERT_FILE=/dev/null SSL_CERT_DIR="${work}/none" KUBEHENGE_LOGIN_FILE="${work}/bridge/config.json" \
        "${work}/bin/kubehenge" "$@"
}

# bridge_start and bridge_stop: the MCP server an assistant runs, fed through descriptor 9.
bridge_start() {
    rm -f "${work}/bridge.in"
    mkfifo "${work}/bridge.in"
    cli mcp "${ui}" --client e2e < "${work}/bridge.in" > "${work}/bridge.out" &
    bridge_pid=$!
    exec 9> "${work}/bridge.in"
    bridge_id=0
    # spellchecker:disable-next-line
    bridge initialize '{"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "e2e", "version": "1"}}'
}
bridge_stop() {
    exec 9>&-
    wait "${bridge_pid}" || fail "kubehenge mcp did not end cleanly"
}

# bridge <method> <params JSON>: one message through the MCP server, its answer in $work/body.
bridge() {
    bridge_id=$((bridge_id + 1))
    jq -cn --argjson i "${bridge_id}" --arg m "$1" --argjson p "$2" '{jsonrpc: "2.0", id: $i, method: $m, params: $p}' >&9
    until_true 120 "the bridge's answer to $1" bridge_answered
}
bridge_answered() {
    jq -ce --argjson i "${bridge_id}" 'select(.id == $i)' "${work}/bridge.out" > "${work}/body" 2> /dev/null
}

# bridge_tool <tool> <arguments JSON>: a tool call through the MCP server.
bridge_tool() {
    bridge tools/call "$(jq -cn --arg n "$1" --argjson a "$2" '{name: $n, arguments: $a}')"
}

# served_certificate: the certificate the appliance serves now, as PEM.
served_certificate() {
    openssl s_client -connect "${ip}:443" < /dev/null 2> /dev/null | openssl x509
}

# etcd_snapshot_since <time>: whether the store holds a snapshot of the cluster taken since then.
etcd_snapshot_since() {
    request "${work}/admin.jar" "${ui}${cluster_path}/etcd-snapshots" &&
        jq -e --arg t "$1" 'any(.snapshots[]?; .time >= $t and .storedSize > 0)' "${work}/body" > /dev/null
}

# assistant_deletes_cluster: an assistant looks after the cluster at $cluster_path, which then goes
# by its request. It needs management_credentials, signs the administrator in again and sets
# $admin_csrf.
assistant_deletes_cluster() {
    step "an assistant is added that does routine work on its own and may hand out the cluster's access"
    # Connecting one, and approving a deletion, take a sign-in of the last five minutes.
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    expect 200 "what assistants can do" request "${work}/admin.jar" "${ui}/api/assistants/actions"
    switches=$(jq -c '(.choices[] | select(.name == "Routine on its own") | .states) as $s
        | [.categories[] | $s[.name] as $state | .actions[] | select(.switch) | {(.name): $state}] | add + {get_kubeconfig: "on"}' "${work}/body")
    ends=$(date -u -d '+1 day' +%Y-%m-%dT%H:%M:%SZ)
    body=$(jq -n --argjson s "${switches}" --arg e "${ends}" '{name: "e2e", switches: $s, ends: $e}')
    expect 201 "adding an assistant" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/assistants" "${body}"
    # The key stays in files: neither an argument nor the output holds it.
    jq -r .key "${work}/body" > "${work}/assistant.key"
    grant=$(jq -r .grant.id "${work}/body")
    : > "${work}/body"
    sed 's/^/Authorization: Bearer /' "${work}/assistant.key" > "${work}/assistant.header"
    key="@${work}/assistant.header"

    step "the key reads over /mcp, and nowhere else"
    # spellchecker:disable-next-line
    expect 200 "initialize" mcp "${key}" initialize '{"protocolVersion": "2025-11-25", "capabilities": {}, "clientInfo": {"name": "e2e", "version": "1"}}'
    # spellchecker:disable-next-line
    body_is '.result.serverInfo.name == "kubehenge"' "initialize did not name the server"
    expect 200 "tools/list" mcp "${key}" tools/list '{}'
    body_is '[.result.tools[].name] as $t | ["list_clusters", "check_cluster_health", "delete_cluster", "get_request"] - $t == []' \
        "tools/list lacks a tool"
    expect 200 "list_clusters" mcp "${key}" tools/call '{"name": "list_clusters", "arguments": {}}'
    body_has "list_clusters does not list ${cluster_name}" --arg n "${cluster_name}" \
        '.result.isError != true and any(.result.structuredContent.clusters[]; .name == $n)'
    of=${cluster_path#/api/clusters/}
    of=$(jq -cn --arg ns "${of%/*}" --arg n "${cluster_name}" '{namespace: $ns, cluster: $n}')
    params=$(jq -cn --argjson a "${of}" '{name: "check_cluster_health", arguments: $a}')
    expect 200 "check_cluster_health" mcp "${key}" tools/call "${params}"
    body_is '.result.isError != true and (.result.structuredContent.verdict | type) == "string"' "the health read did not answer"
    expect 401 "the key on /api" request "${work}/assistant.jar" -H "${key}" "${ui}/api/clusters"
    expect 401 "a wrong key on /mcp" mcp 'Authorization: Bearer khk_wrong' tools/list '{}'
    grep -qi '^www-authenticate: Bearer .*resource_metadata="https://' "${work}/headers" ||
        fail "the 401 names no resource metadata"

    step "connect asks about a certificate this computer does not know"
    tar -xzf "${release}" -C "${work}" ./bin/kubehenge
    if cli mcp connect "${ui}" --client e2e > "${work}/connect" 2>&1; then
        fail "connect took a certificate nothing vouches for"
    fi
    fingerprint=$(served_certificate | openssl x509 -noout -fingerprint -sha256 | cut -d= -f2)
    grep -qF "SHA-256 ${fingerprint}" "${work}/connect" || fail "connect does not name the certificate"
    grep -qF 'Trust this certificate, or stop?' "${work}/connect" || fail "connect does not ask about the certificate"

    step "connect with the fingerprint gives the sign-in link, and the person allows it"
    cli mcp connect "${ui}" --client e2e --fingerprint "${fingerprint}" > "${work}/connect" 2>&1 ||
        fail "connect with the fingerprint failed"
    link=$(grep -o "${ui}/oauth/authorize?[^[:space:]]*" "${work}/connect") || fail "connect gave no sign-in link"
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    expect 302 "the sign-in link" request "${work}/admin.jar" -D "${work}/headers" "${link}"
    consent=$(grep -i '^location:' "${work}/headers" | sed 's/.*[?]request=//' | tr -d '\r')
    body=$(jq -n --argjson s "${switches}" --arg e "${ends}" '{name: "e2e-bridge", switches: $s, ends: $e, allow: true}')
    expect 200 "allowing the assistant" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/assistants/consent/${consent}" "${body}"
    back=$(jq -r .location "${work}/body")
    # The browser's way back, to the command line that waits on this node.
    curl -sS --fail --noproxy '*' "${back}" | grep -q 'Kubehenge is connected' || fail "the sign-in did not finish"
    cli mcp connect "${ui}" --client e2e > "${work}/connect" 2>&1 || fail "connect after the sign-in failed"
    grep -q '^Connected' "${work}/connect" || fail "connect does not say it is connected"

    step "the assistant silences one machine and lifts the silence"
    bridge_start
    namespace=$(printf '%s' "${of}" | jq -r .namespace)
    machines=/apis/cluster.x-k8s.io/v1beta2/namespaces/${namespace}/machines
    machine=$(management_get "${machines}?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D${cluster_name}" | jq -er '.items[0].metadata.name') ||
        fail "the cluster has no machine"
    silenced_until=$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%SZ)
    asked=$(jq -cn --argjson a "${of}" --arg m "${machine}" --arg u "${silenced_until}" '$a + {machine: $m, until: $u}')
    bridge_tool silence_alerts "${asked}"
    body_is '.result.isError != true and .result.structuredContent.state == "done"' "the silence did not run"
    silence=$(management_get "${machines}/${machine}" | jq -r '.metadata.annotations["kubehenge.dev/silence"]')
    [ "${silence}" = "${silenced_until}" ] || fail "the machine ${machine} is silenced until ${silence}, not ${silenced_until}"
    asked=$(jq -cn --argjson a "${of}" --arg m "${machine}" '$a + {machine: $m, undo: true}')
    bridge_tool silence_alerts "${asked}"
    body_is '.result.isError != true and .result.structuredContent.state == "done"' "lifting the silence did not run"
    management_get "${machines}/${machine}" |
        jq -e '.kind == "Machine" and .metadata.annotations["kubehenge.dev/silence"] == null' > /dev/null ||
        fail "the machine ${machine} is still silenced"

    step "a backup without a backup target is not taken, and the assistant is offered an etcd snapshot"
    bridge_tool back_up_cluster "${of}"
    body_has "the backup does not offer an etcd snapshot" --arg n "${cluster_name}" \
        '.result.structuredContent.ask.question == $n + " has no backup target. Set one on its Backups page, or take an etcd snapshot now?"'

    step "the assistant takes an etcd snapshot, which reaches the store, and gets the link to it"
    since=$(date -u -d '-1 minute' +%Y-%m-%dT%H:%M:%SZ)
    bridge_tool take_etcd_snapshot "${of}"
    body_is '.result.isError != true and .result.structuredContent.state == "done"' "the snapshot was not asked for"
    until_true 900 "a new etcd snapshot of ${cluster_name} in the store" etcd_snapshot_since "${since}"
    asked=$(printf '%s' "${of}" | jq -c '. + {view: "etcd_snapshot"}')
    bridge_tool get_kubeconfig "${asked}"
    body_has "the link does not lead to the cluster's snapshots" --arg p "/clusters/${namespace}/${cluster_name}/backups" \
        '.result.isError != true and (.result.structuredContent.link | startswith("https://") and endswith($p))'

    step "the assistant asks to delete the cluster, is asked about the backup, and sends the request"
    asked=$(jq -cn --argjson a "${of}" '$a + {reason: "The test is over"}')
    bridge_tool delete_cluster "${asked}"
    body_is '.result.structuredContent.ask.argument == "answers.backup"' "the deletion does not ask about the backup"
    asked=$(printf '%s' "${asked}" | jq -c '. + {answers: {backup: "none"}, deleteEtcdSnapshots: false}')
    bridge_tool delete_cluster "${asked}"
    body_is '.result.isError != true and .result.structuredContent.state == "waiting"' "the deletion does not wait"
    id=$(jq -r .result.structuredContent.id "${work}/body")

    step "the person approves with kubehenge approve and an API token, and the assistant sees it"
    expect 401 "the key approving the request" request "${work}/assistant.jar" -H "${key}" \
        -H 'Content-Type: application/json' -d "{\"confirm\": \"${cluster_name}\"}" "${ui}/api/assistants/requests/${id}/approve"
    token=$(pvesh create "/access/users/${admin}/token/e2e" --privsep 0 --output-format json | jq -r '."full-tokenid" + "=" + .value')
    printf '%s\n' "${cluster_name}" |
        KUBEHENGE_URL=${ui} KUBEHENGE_PROXMOX_TOKEN=${token} KUBEHENGE_CA=${ca} cli approve "${id}" > "${work}/approve" ||
        fail "kubehenge approve failed"
    grep -q '^done' "${work}/approve" || fail "the approved request did not end as done"
    pvesh delete "/access/users/${admin}/token/e2e" > /dev/null
    get=$(jq -cn --arg id "${id}" '{id: $id}')
    bridge_tool get_request "${get}"
    body_is '.result.structuredContent.state == "done"' "the assistant does not see its request done"

    step "the certificate is renewed, and the next call works without a question"
    bridge_stop
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    expect 200 "renewing the certificate" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/certificate/self-signed" '{}'
    # A new process makes a new connection, which meets the new certificate.
    bridge_start
    bridge_tool get_request "${get}"
    body_is '.result.isError != true and .result.structuredContent.state == "done"' "the call after the renewal failed"
    body_is 'any(.result.content[]; .text == "The certificate was replaced. The appliance proved it is the same one.")' \
        "the bridge does not say the certificate was replaced"
    bridge_stop
    # Back to the installer's certificate, which the lane's later requests trust.
    installer_ca=${ca}
    served_certificate > "${work}/renewed.pem"
    ca=${work}/renewed.pem
    expect 200 "the installer's certificate again" delete "${work}/admin.jar" "${admin_csrf}" "${ui}/api/appliance/certificate"
    ca=${installer_ca}
    until_true 1800 "the cluster to be gone" cluster_gone

    step "Stop refuses the key at once, and no log holds it"
    expect 204 "stopping the assistant" delete "${work}/admin.jar" "${admin_csrf}" "${ui}/api/assistants/${grant}"
    expect 401 "the stopped assistant's key" mcp "${key}" tools/list '{}'
    pct exec "${ctid}" -- journalctl -u kubehenge.service --no-pager > "${work}/appliance.log"
    pct exec "${ctid}" -- cat /var/lib/kubehenge/assistant-activity.jsonl > "${work}/assistant.log"
    grep -q 'assistant connected' "${work}/appliance.log" || fail "the appliance's log does not hold the assistant"
    if grep -qFf "${work}/assistant.key" "${work}/appliance.log" "${work}/assistant.log"; then
        fail "a log holds the assistant's key"
    fi
}
