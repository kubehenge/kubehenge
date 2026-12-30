#!/bin/sh
# The care of an installed appliance: its certificate, templates, recovery key, etcd backups,
# release pins, export and settings. test/e2e/appliance.sh sources this file once its management
# cluster runs.

# shellcheck disable=SC2154,SC2016,SC2034 # the lane's variables, jq's, and cli_ca, which cli reads.

care=/root/e2e-care
if [ -n "${KUBEHENGE_E2E_EGRESS:-}${KUBEHENGE_E2E_RECREATE:-}${KUBEHENGE_E2E_DEAD_HOST:-}" ]; then
    step "the appliance's certificate, templates, keys, pins, export and settings"
    echo "skipped: the plain appliance lane covers them, and nothing this lane adds changes them"
else
    sign_in "${work}/admin.jar" "${admin}"
    admin_csrf=${csrf}
    pct exec "${ctid}" -- mkdir -p "${care}"

    step "the interface's certificate: an uploaded one served, a short-lived one refused, the installer's again"
    printf 'subjectAltName = IP:%s,IP:127.0.0.1\nextendedKeyUsage = serverAuth\n' "${ip}" > "${work}/care.cnf"
    for days in 1 2; do
        openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=kubehenge-e2e-interface \
            -keyout "${work}/${days}.key" -out "${work}/${days}.csr" 2> /dev/null
        openssl x509 -req -in "${work}/${days}.csr" -CA "${work}/s3/ca.crt" -CAkey "${work}/s3/ca.key" \
            -CAserial "${work}/s3/ca.srl" -days "${days}" -extfile "${work}/care.cnf" -out "${work}/${days}.crt" 2> /dev/null
        pct push "${ctid}" "${work}/${days}.crt" "${care}/${days}.crt"
        pct push "${ctid}" "${work}/${days}.key" "${care}/${days}.key"
    done
    pct push "${ctid}" "${work}/s3/ca.crt" "${care}/ca.crt"
    # served: the fingerprint of the certificate the interface serves now.
    served() {
        openssl s_client -connect "${ip}:443" < /dev/null 2> /dev/null | openssl x509 -noout -fingerprint -sha256
    }
    uploaded=$(openssl x509 -in "${work}/2.crt" -noout -fingerprint -sha256)
    cli "${admin}" certificate replace "${care}/2.crt" "${care}/2.key" "${care}/ca.crt"
    cli_says true uploaded "the certificate was not replaced"
    got=$(served)
    [ "${got}" = "${uploaded}" ] || fail "the interface does not serve the uploaded certificate"
    cli_ca=${care}/ca.crt
    cli "${admin}" certificate replace "${care}/1.crt" "${care}/1.key" "${care}/ca.crt"
    cli_says false "Send one valid for at least another day" "a certificate that ends within a day was not refused"
    got=$(served)
    [ "${got}" = "${uploaded}" ] || fail "a refused certificate replaced the one served"
    cli "${admin}" certificate reset --yes
    cli_says true installer "the installer's certificate is not back"
    cli_ca=
    until_true 30 "the interface on the installer's certificate" answers
    cli "${admin}" certificate
    cli_says true installer "the login does not trust the installer's certificate again"

    step "a VM template listed, and the stored specs still opening with a rotated recovery key"
    # The stand-in template of the spec step, again: a spec is only admitted with one of its release.
    spec_vmid=$(pvesh get /cluster/nextid --output-format json | jq -r .)
    qm create "${spec_vmid}" --name "kubehenge-talos-${talos}" --pool kubehenge-templates --memory 64 \
        --tags "kubehenge;talos-${talos}" > /dev/null
    qm template "${spec_vmid}" > /dev/null
    # Proxmox VE reports a new VM's status as unknown until pvestatd's next round, so it is listed late.
    # vm_template_listed: whether the list's standard output has the VM template.
    vm_template_listed() {
        seen=$(pct exec "${ctid}" -- kubehenge template list 2>&1 < /dev/null) || true
        printf '%s\n' "${seen}" | grep -q "^${spec_vmid} "
    }
    until_true 60 "the VM template in the template list" vm_template_listed
    until_true 600 "the Talos template offered to new clusters" template_offered
    spec_key=${s3_endpoint}/kubehenge-e2e/ci/clusters/clusters.e2e-spec/cluster.yaml
    s3 -o "${work}/spec-before.yaml" "${spec_key}"
    cli "${admin}" spec-key rotate
    cli_says true "the stored specs are re-sealed" "the recovery key was not rotated"
    s3 -o "${work}/spec-after.yaml" "${spec_key}"
    # opens <spec file> <jq filter> <message>: a dry run of a cluster from the spec, which opens its
    # Secrets with the appliance's recovery key and names those it cannot.
    opens() {
        body=$(jq -n --rawfile s "$1" '{spec: $s}')
        expect 200 "a dry run from the stored spec" post "${work}/admin.jar" "${admin_csrf}" "${ui}/api/cluster-specs?dryRun=All" "${body}"
        body_is "$2" "$3"
    }
    opens "${work}/spec-after.yaml" '.skipped == null' "the re-sealed spec does not open"
    opens "${work}/spec-before.yaml" '[.skipped[]? | select(contains("e2e-spec.backup"))] | length == 1' \
        "the old recovery key's spec still opens"
    qm destroy "${spec_vmid}" --purge > /dev/null
    spec_vmid=

    step "the etcd backups' access key changed, and the backups switched off and on"
    for f in "key:${s3_secret}" "next:${s3_secret}next" "wrong:not-${s3_secret}"; do
        printf '%s' "${f#*:}" > "${work}/${f%%:*}"
        pct push "${ctid}" "${work}/${f%%:*}" "${care}/${f%%:*}"
    done
    # set_up <access key ID> <secret file>: the backups as before, with this key.
    set_up() {
        cli "${admin}" etcd-backups set-up --target e2e --every-hours 6 --keep 2 --access-key-id "$1" \
            --secret-access-key-file "${care}/$2" --passphrase-file /root/e2e-passphrase
    }
    set_up "${s3_key}next" wrong
    cli_says false "reading the snapshots' key: reading ci/management/identity.age: Access Denied" \
        "a secret access key the target refuses was not refused for that"
    set_up "${s3_key}next" next
    cli_says true e2e "the backups' access key was not changed"
    stored=$(pct exec "${ctid}" -- cat /var/lib/kubehenge/etcd-backup/keys.json | jq -r .accessKeyID)
    [ "${stored}" = "${s3_key}next" ] || fail "the appliance does not keep the new access key"
    cli "${admin}" etcd-backups take
    cli_says true "Taken: " "no snapshot was taken with the new access key"
    cli "${admin}" etcd-backups key -f "${care}/snapshot.key" --passphrase-file /root/e2e-passphrase
    cli_says true "Saved to" "the snapshots' key was not handed out"
    pct exec "${ctid}" -- grep -q '^AGE-SECRET-KEY' "${care}/snapshot.key" || fail "the snapshots' key is no age identity"
    cli "${admin}" etcd-backups off
    cli_says true "Backups off" "the backups were not switched off"
    expect 200 "the etcd backups switched off" request "${work}/admin.jar" "${backups}"
    body_is '.settings == null' "the backups are still set up"
    set_up "${s3_key}" key
    cli_says true e2e "the backups were not switched on again"
    until_true 300 "the first scheduled snapshot after that" snapshot_taken ''
    cli "${admin}" etcd-backups take
    cli_says true "Taken: " "no snapshot was taken after switching the backups on again"
    taken=$(sed -n 's/^Taken: //p' "${work}/cli")

    step "a k3s release pinned, checked and unpinned"
    # One the build does not ship a pin for.
    pin=v1.32.5+k3s1
    cli_ok=true
    pct exec "${ctid}" -- kubehenge release pin "${pin}" > "${work}/cli" 2>&1 < /dev/null || cli_ok=false
    cli_says false "add --yes" "a release was pinned unconfirmed"
    cli_ok=true
    pct exec "${ctid}" -- kubehenge release pin "${pin}" --yes > "${work}/cli" 2>&1 < /dev/null || cli_ok=false
    cli_says true "pinned ${pin}" "the release was not pinned"
    mapi GET /api/v1/namespaces/kubehenge-system/configmaps/kubehenge-release-pins
    body_has "the management cluster holds no pin of ${pin}" --arg v "${pin}" 'tostring | contains($v)'
    cli_ok=true
    pct exec "${ctid}" -- kubehenge release unpin "${pin}" > "${work}/cli" 2>&1 < /dev/null || cli_ok=false
    cli_says true "unpinned ${pin}" "the release was not unpinned"
    expect 200 "the release pins" request "${work}/admin.jar" "${ui}/api/release-pins"
    body_is '.pins == []' "the pin is still there"

    step "the appliance's state exported, and imported into the appliance emptied of it"
    printf 'e2e-export-%s' "${spec_marker}" > "${work}/export"
    pct push "${ctid}" "${work}/export" "${care}/export"
    cli "${admin}" export -f "${care}/export.age" --passphrase-file /root/e2e-passphrase --export-passphrase-file "${care}/export"
    cli_says true "Exported to" "the state was not exported"
    cli "${admin}" import "${care}/export.age" --export-passphrase-file "${care}/export"
    cli_says false "has a management cluster already" "an import over a management cluster was not refused"
    # What makes it a new appliance is moved aside, and put back after.
    pct exec "${ctid}" -- sh -ec 'systemctl stop kubehenge.service
        cd /var/lib/kubehenge
        mkdir e2e-aside
        mv management etcd-backup interface.kubeconfig e2e-aside/
        systemctl start kubehenge.service'
    until_true 120 "the interface without its management cluster" answers
    cli "${admin}" import "${care}/export.age" --export-passphrase-file "${care}/wrong"
    cli_says false "does not open the export" "a wrong export passphrase was not refused"
    cli "${admin}" import "${care}/export.age" --export-passphrase-file "${care}/export"
    cli_says true "Imported. Restore a snapshot next." "the export was not imported"
    cli "${admin}" etcd-backups snapshots
    cli_says true "${taken}" "the imported backups do not list ${taken}"
    pct exec "${ctid}" -- sh -ec 'systemctl stop kubehenge.service
        cd /var/lib/kubehenge
        rm -rf management etcd-backup
        mv e2e-aside/* .
        rmdir e2e-aside
        systemctl start kubehenge.service'
    until_true 120 "the interface with its management cluster again" answers
    sign_in "${work}/admin.jar" "${admin}"
    expect 200 "the ClusterClasses after that" request "${work}/admin.jar" "${ui}/api/classes"

    step "an older state's settings refused, taken over, then applied with one namespace more"
    cli "${admin}" settings get --output json
    cli_says true '"extraClusterNamespaces"' "the settings were not printed"
    pct exec "${ctid}" -- kubehenge appliance settings get --output json > "${work}/saved.json"
    jq '.extraClusterNamespaces += ["e2e-settings"]' "${work}/saved.json" > "${work}/edited.json"
    pct push "${ctid}" "${work}/edited.json" "${care}/settings.json"
    # What a snapshot rollback or an older backup of the appliance holds: an earlier apply's number.
    pct exec "${ctid}" -- sh -c 'echo "{\"generation\":0}" > /var/lib/kubehenge/management/lease.json'
    apply_settings() {
        cli "${admin}" settings apply -f "${care}/settings.json" --passphrase-file /root/e2e-passphrase
    }
    apply_settings
    cli_says false "as after a snapshot rollback" "an older state was applied over a newer one"
    cli "${admin}" take-over --passphrase-file /root/e2e-passphrase
    cli_says false "Give --overwrite" "a take-over went ahead unconfirmed"
    cli "${admin}" take-over --overwrite --passphrase-file /root/e2e-passphrase
    cli_says true "Taken over" "the state was not taken over"
    apply_settings
    cli_says true "Applied the settings" "the settings were not applied after the take-over"
    mapi GET /api/v1/namespaces/e2e-settings
    # namespace_offered: whether the interface offers the namespace the settings added.
    namespace_offered() {
        expect 200 "the session" request "${work}/admin.jar" "${ui}/api/session"
        jq -e '.namespaces | index("e2e-settings")' "${work}/body" > /dev/null
    }
    until_true 180 "the interface offering the new namespace" namespace_offered
    pct exec "${ctid}" -- rm -rf "${care}"
fi
