#!/bin/sh
# An AI assistant on the appliance, from its key to Stop. It asks to delete the lane's cluster, and
# the administrator approves. A lane sources this file after common.sh.

# shellcheck disable=SC2154,SC2016 # the lane's variables, and jq's.

# mcp <header> <method> <params JSON>: one JSON-RPC call to /mcp with the header curl's -H takes, the
# answer in $work/body, its status in $work/status and its headers in $work/headers.
mcp() {
    message=$(jq -cn --arg m "$2" --argjson p "$3" '{jsonrpc: "2.0", id: 1, method: $m, params: $p}')
    request "${work}/assistant.jar" -D "${work}/headers" -H "$1" -H 'Content-Type: application/json' \
        -H 'Accept: application/json, text/event-stream' -H 'Mcp-Protocol-Version: 2025-11-25' -d "${message}" "${ui}/mcp"
}

# assistant_deletes_cluster: the cluster at $cluster_path goes by an assistant's request. It signs
# the administrator in again and sets $admin_csrf.
assistant_deletes_cluster() {
    step "an assistant is added with the approval choice"
    # Connecting one, and approving a deletion, take a sign-in of the last five minutes.
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    expect 200 "what assistants can do" request "${work}/admin.jar" "${ui}/api/assistants/actions"
    switches=$(jq -c '(.choices[] | select(.name == "Ask me first") | .states) as $s
        | [.categories[] | $s[.name] as $state | .actions[] | select(.switch) | {(.name): $state}] | add' "${work}/body")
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

    step "the assistant asks to delete the cluster, and the request waits for the person"
    params=$(jq -cn --argjson a "${of}" '{name: "delete_cluster", arguments: ($a + {reason: "The test is over"})}')
    expect 200 "delete_cluster" mcp "${key}" tools/call "${params}"
    body_is '.result.isError != true and .result.structuredContent.state == "waiting"' "the deletion does not wait"
    id=$(jq -r .result.structuredContent.id "${work}/body")
    expect 200 "delete_cluster again" mcp "${key}" tools/call "${params}"
    body_has "asking again made another request" --arg id "${id}" '.result.structuredContent.id == $id'
    body=$(jq -n --arg n "${cluster_name}" '{confirm: $n}')
    approve=${ui}/api/assistants/requests/${id}/approve
    expect 401 "the key approving its own request" request "${work}/assistant.jar" -H "${key}" \
        -H 'Content-Type: application/json' -d "${body}" "${approve}"

    step "the person approves, and the cluster goes"
    expect 200 "approving the deletion" post "${work}/admin.jar" "${admin_csrf}" "${approve}" "${body}"
    body_is '.state == "done"' "the approved request did not end as done"
    params=$(jq -cn --arg id "${id}" '{name: "get_request", arguments: {id: $id}}')
    expect 200 "get_request" mcp "${key}" tools/call "${params}"
    body_is '.result.structuredContent.state == "done"' "the assistant does not see its request done"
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
