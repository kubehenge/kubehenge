#!/bin/sh
# Throwaway proofs, never merged. p6 needs only the CI host's Proxmox VE, p5 the lane's management cluster.
# Every status tested here is the answer looked for.
# shellcheck disable=SC2310
set -eu

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=common.sh
. "${here}/common.sh"

part=${1:?the part}
work=${2:?the work directory}
out=${work}/hardware-proof.txt

record() {
    said=$(printf '%s' "$3" | tr '\n' ' ' | cut -c 1-900)
    printf 'PROOF %s: %s = %s\n' "$1" "$2" "${said}" | tee -a "${out}"
}
could_not_run() {
    record "$1" "$2" "COULD NOT RUN: $3"
    : > "${work}/hardware-proof.broken"
}
prove() {
    status=0
    timeout -k 30 "$3" sh "$0" "$2" "${work}" || status=$?
    [ "${status}" -eq 0 ] || record "$1" "the proof" "did not finish (exit ${status}, limit $3 s), see the test log"
}
# The status is the answer: this waits without failing the proof.
within() {
    within_limit=$(($(date +%s) + $1))
    shift
    until "$@"; do
        within_now=$(date +%s)
        [ "${within_now}" -lt "${within_limit}" ] || return 1
        sleep 5
    done
}
since() {
    since_now=$(date +%s)
    echo $((since_now - $1))
}

# ---- P6 ----
node_ip=172.20.99.60
node_vm=9900
card=0000:00:10.0

pve() { docker exec kubehenge-e2e-pve "$@"; }
node() { pve ssh -q -i /root/hwproof -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 "debian@${node_ip}" "$@"; }

p6() {
    step "P6a: what the CI host's Proxmox VE has"
    cpu=$(pve sh -c "grep -m1 'model name' /proc/cpuinfo | cut -d: -f2")
    groups=$(pve sh -c 'ls /sys/kernel/iommu_groups 2> /dev/null | wc -l')
    vfio=$(pve sh -c 'ls /dev/vfio 2>&1' || true)
    nested=$(pve sh -c 'cat /sys/module/kvm_*/parameters/nested 2> /dev/null' || true)
    kvm=$(pve sh -c 'ls -l /dev/kvm 2>&1' || true)
    said=$(sudo -n dmesg | grep -iE 'DMAR|AMD-Vi|IOMMU' | tail -n 5 || true)
    record P6a "the CI host" "CPU${cpu}; IOMMU groups ${groups}; /dev/vfio: ${vfio}; nested KVM: ${nested}; ${kvm}; kernel: ${said:-nothing about an IOMMU}"

    step "P6: a Proxmox VE node in a VM with a virtual IOMMU and an emulated card"
    version=$(pve pveversion | cut -d/ -f2)
    image=debian-13-generic-amd64-20261231-2709.qcow2
    pve curl -fsSL --proto '=https' --retry 5 -o "/var/lib/vz/${image}" "https://cloud.debian.org/images/cloud/trixie/20261231-2709/${image}"
    pve sh -c "echo '4fdebd4ab7a53cbda68137f4831551c8d64b0560ec406506bce3d4ecd515b75353ded910e9eb051144d2ef2b4e74d05221c2e6eb5c5b29dcdc9e30ffb88d9ab4  /var/lib/vz/${image}' | sha512sum -c --quiet -"
    pve curl -fsSL --proto '=https' --retry 5 -o /var/lib/vz/cirros.img https://github.com/cirros-dev/cirros/releases/download/0.6.3/cirros-0.6.3-x86_64-disk.img
    pve sh -c "echo '7d6355852aeb6dbcd191bcda7cd74f1536cfe5cbf8a10495a7283a8396e4b75b  /var/lib/vz/cirros.img' | sha256sum -c --quiet -"
    pve ssh-keygen -q -t ed25519 -N '' -f /root/hwproof
    pve qm create "${node_vm}" --name hw --ostype l26 --cores 4 --memory 5120 --balloon 0 --cpu host \
        --machine q35,viommu=intel --scsihw virtio-scsi-single --scsi0 "local:0,import-from=/var/lib/vz/${image}" \
        --boot order=scsi0 --net0 virtio,bridge=vmbr0 --serial0 socket --ide2 local:cloudinit --ciuser debian \
        --sshkeys /root/hwproof.pub --ipconfig0 "ip=${node_ip}/24,gw=172.20.99.1" --nameserver 172.20.99.1 \
        --args '-device e1000e,bus=pcie.0,addr=0x10'
    pve qm disk resize "${node_vm}" scsi0 20G
    pve qm start "${node_vm}"
    until_true 420 "the node answering SSH" node true
    for file in "${here}/hardware-proof.sh" "${here}/common.sh" "${here}/pve/no-kernel.pref"; do
        base=$(basename "${file}")
        docker exec -i kubehenge-e2e-pve sh -c "cat > /root/${base}" < "${file}"
        docker exec kubehenge-e2e-pve sh -c "ssh -q -i /root/hwproof -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null debian@${node_ip} 'cat > /var/tmp/${base}' < /root/${base}"
    done
    docker exec kubehenge-e2e-pve sh -c "ssh -q -i /root/hwproof -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null debian@${node_ip} 'cat > /var/tmp/cirros.img' < /var/lib/vz/cirros.img"
    node "sudo sh /var/tmp/hardware-proof.sh node-install ${version}"
    node 'sudo systemctl reboot' || true
    sleep 20
    until_true 300 "the node back with its Proxmox VE" node 'sudo pvesh get /version > /dev/null 2>&1'
    { node 'sudo sh /var/tmp/hardware-proof.sh node-proof /var/tmp' || : > "${work}/node-stopped"; } | tee "${work}/hardware-proof-node.log"
    [ ! -e "${work}/node-stopped" ] || fail "the proof inside the node stopped before its end"
}

node_install() {
    export DEBIAN_FRONTEND=noninteractive
    cloud-init status --wait > /dev/null || true
    touch /etc/cloud/cloud-init.disabled
    hostnamectl set-hostname hw
    sed -i '/[[:space:]]hw\([[:space:]]\|$\)/d' /etc/hosts
    echo "${node_ip} hw" >> /etc/hosts
    cp /var/tmp/no-kernel.pref /etc/apt/preferences.d/no-kernel.pref
    apt-get update -qq
    apt-get install -y -qq ca-certificates curl jq socat > /dev/null
    curl -fsSL --proto '=https' --retry 5 -o /usr/share/keyrings/proxmox-archive-keyring.gpg https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
    echo '136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45  /usr/share/keyrings/proxmox-archive-keyring.gpg' | sha256sum -c --quiet -
    printf '%s\n' 'Types: deb' 'URIs: http://download.proxmox.com/debian/pve' 'Suites: trixie' \
        'Components: pve-no-subscription' 'Signed-By: /usr/share/keyrings/proxmox-archive-keyring.gpg' \
        > /etc/apt/sources.list.d/pve-install-repo.sources
    echo 'postfix postfix/main_mailer_type select Local only' | debconf-set-selections
    echo 'postfix postfix/mailname string hw.e2e.internal' | debconf-set-selections
    apt-get update -qq
    apt-get install -y -qq --no-install-recommends "pve-manager=$1" qemu-server pve-container pve-cluster postfix > /dev/null
    rm -f /etc/apt/sources.list.d/pve-enterprise.sources
    # shellcheck disable=SC2016 # grub expands it.
    echo 'GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX intel_iommu=on iommu=pt vfio_iommu_type1.allow_unsafe_interrupts=1"' \
        > /etc/default/grub.d/zz-iommu.cfg
    update-grub
}

api() {
    method=$1 path=$2
    shift 2
    curl -sS -i --cacert /etc/pve/pve-root-ca.pem -H "Authorization: PVEAPIToken=hw@pve!capmox=${secret}" \
        -X "${method}" "https://localhost:8006/api2/json/${path}" "$@" | tr -d '\r' | sed -n '1p;$p' | tr '\n' ' '
}
# The API answers with a task; its exit status is Proxmox VE's own verdict.
task() {
    answer=$(api "$@")
    upid=$(printf '%s' "${answer}" | grep -o 'UPID:[^"]*' || true)
    [ -n "${upid}" ] || {
        printf '%s\n' "${answer}"
        return 0
    }
    within 120 task_ended "${upid}" || true
    ended=$(pvesh get "/nodes/hw/tasks/${upid}/status" --output-format json | jq -r '.exitstatus // "still running"')
    case ${ended} in
        WARNINGS*)
            warned=$(pvesh get "/nodes/hw/tasks/${upid}/log" --output-format json |
                jq -r '[.[].t | select(test("warn"; "i"))] | join("; ")')
            ended="${ended}, done with the warning: ${warned}"
            ;;
        *) ;;
    esac
    printf '%s\n' "${ended}"
}
task_ended() { pvesh get "/nodes/hw/tasks/$1/status" --output-format json | jq -e '.status == "stopped"' > /dev/null; }
# A step the proofs stand on: its failure is recorded, marks the run as not done, and the next one still runs.
try() {
    try_proof=$1 try_what=$2
    shift 2
    "$@" > /var/tmp/try.log 2>&1
    try_status=$?
    cat /var/tmp/try.log
    [ "${try_status}" -eq 0 ] ||
        could_not_run "${try_proof}" "${try_what}" "exit ${try_status}: $(tail -n 4 /var/tmp/try.log)"
}
grant() { try P6c "granting $2 on $1" pveum acl modify "$1" --users hw@pve --roles "$2"; }
revoke() { try P6c "revoking $2 on $1" pveum acl delete "$1" --users hw@pve --roles "$2"; }
attach() { task POST "nodes/hw/qemu/$1/config" --data-urlencode "hostpci0=mapping=gpu,pcie=1"; }
# Logs in on the guest's serial console with the login cirros prints there, and lists its PCI devices.
serial_client() {
    cat > /var/tmp/serial.py << 'EOF'
import re, socket, sys, time

console = socket.socket(socket.AF_UNIX)
console.connect(sys.argv[1])
console.settimeout(5)
seen = b""


def until(pattern, limit, nudge=False):
    global seen
    end = time.monotonic() + limit
    while time.monotonic() < end:
        found = re.search(pattern, seen)
        if found:
            got, seen = seen[: found.end()], seen[found.end() :]
            return got
        try:
            chunk = console.recv(4096)
        except TimeoutError:
            if nudge:
                console.sendall(b"\n")
            continue
        if not chunk:
            sys.exit(f"the console closed, last: {seen[-300:]!r}")
        seen += chunk
    return None


def need(pattern, limit, nudge=False):
    got = until(pattern, limit, nudge)
    if got is None:
        sys.exit(f"no {pattern!r} on the console, last: {seen[-300:]!r}")
    return got


for attempt in range(3):
    need(rb"login: ", 300, True)
    console.sendall(b"cirros\n")
    if until(rb"Password:", 30) is None:
        continue
    console.sendall(b"gocubsgo\n")
    if until(rb"\$ ", 30) is not None:
        break
else:
    sys.exit(f"no shell after 3 logins, last: {seen[-300:]!r}")
console.sendall(
    b'sudo dmesg -n 1; for d in /sys/bus/pci/devices/*; do echo "GUEST-PCI $(cat $d/vendor):$(cat $d/device)"; done; echo GUEST-PCI-""DONE\n'
)
print(need(rb"\nGUEST-PCI-DONE", 60).decode(errors="replace"))
EOF
}
# The guest's device lines, or a line starting "no answer".
guest_pci() {
    if python3 /var/tmp/serial.py "/var/run/qemu-server/$1.serial0" > /var/tmp/guest.log 2>&1; then
        tr -d '\r' < /var/tmp/guest.log | grep -a '^GUEST-PCI 0x'
    else
        printf 'no answer: %s\n' "$(tail -n 1 /var/tmp/guest.log)"
    fi
}
qemu_pci() {
    pvesh create "/nodes/hw/qemu/$1/monitor" --command 'info pci' 2>&1 | grep -E 'PCI device|id "|rror'
}
running() { qm status "$1" | grep -q running; }
# Proxmox VE cleans up after a stopped guest under the guest's lock, so the next command has to wait for it.
stopped() {
    if running "$1"; then qm stop "$1" || return 1; fi
    ! pgrep -f "qm cleanup $1( |\$)" > /dev/null
}
stop_guest() {
    within 120 stopped "$1" > /var/tmp/stop.log 2>&1 ||
        could_not_run P6d "stopping guest $1" "$(tail -n 3 /var/tmp/stop.log)"
}
# What the token's start said, and whether the guest runs afterwards.
start_guest() {
    if running "$1"; then
        echo "not tried: the guest still runs from before"
        return 0
    fi
    started_said=$(task POST "nodes/hw/qemu/$1/status/start")
    if running "$1"; then
        echo "the guest started (task: ${started_said})"
    else
        echo "the guest did not start (task: ${started_said})"
    fi
}
make_guests() {
    qm create 100 --name guest --pool hw --ostype l26 --memory 256 --machine q35 --scsihw virtio-scsi-pci --net0 virtio \
        --scsi0 local:0,import-from=/var/tmp/cirros.img --boot order=scsi0 --serial0 socket --vga serial0 \
        --ide2 local:cloudinit && qm template 100
}

node_proof() {
    # A failing step records what it saw and the next one still runs.
    set +e
    step "P6b: the emulated card in the node"
    try P6b "loading vfio-pci" modprobe vfio-pci
    groups=$(find /sys/kernel/iommu_groups -mindepth 1 -maxdepth 1 | wc -l)
    remapping=$(dmesg | grep -iE 'DMAR|remapping' | grep -iE 'enabled|IOMMU|error' | tail -n 4)
    if [ ! -e "/sys/bus/pci/devices/${card}/iommu_group" ]; then
        record P6b "a virtual IOMMU in the node" "no IOMMU group for the card; ${groups} groups; ${remapping}"
        return 0
    fi
    group=$(readlink "/sys/bus/pci/devices/${card}/iommu_group")
    group=${group##*/}
    members=$(ls "/sys/kernel/iommu_groups/${group}/devices")
    ids=
    for file in vendor device subsystem_vendor subsystem_device; do
        v=$(cat "/sys/bus/pci/devices/${card}/${file}")
        ids="${ids} ${v#0x}"
    done
    # shellcheck disable=SC2086 # four ids, one word each.
    set -- ${ids}
    record P6b "a virtual IOMMU in the node" "card $1:$2 in group ${group} of ${groups}, members: ${members}; ${remapping}"

    step "P6c: a resource mapping, and a token with capmox's rights and the design's two"
    try P6c "allowing images on local" pvesm set local --content images,iso,vztmpl,import,rootdir
    try P6c "the resource mapping" pvesh create /cluster/mapping/pci --id gpu --map "node=hw,path=${card},id=$1:$2,subsystem-id=$3:$4,iommugroup=${group}"
    try P6c "the pool" pveum pool add hw
    try P6c "the user" pveum user add hw@pve
    secret=$(pveum user token add hw@pve capmox --privsep 0 --output-format json | jq -r .value)
    [ -n "${secret}" ] || could_not_run P6c "the token" "none was made"
    try P6c "the base role" pveum role add hwbase --privs 'VM.Allocate VM.Audit VM.Clone VM.Config.CDROM VM.Config.CPU VM.Config.Disk VM.Config.Memory VM.Config.Network VM.Config.Options VM.PowerMgmt Datastore.AllocateSpace Datastore.Audit'
    try P6c "the Mapping.Use role" pveum role add hwmap --privs Mapping.Use
    try P6c "the VM.Config.HWType role" pveum role add hwtype --privs VM.Config.HWType
    grant /pool/hw hwbase
    grant /storage/local hwbase
    try P6c "the guest template" make_guests
    for id in 101 102; do
        said=$(task POST nodes/hw/qemu/100/clone --data "newid=${id}" --data pool=hw)
        qm config "${id}" > /dev/null 2>&1 || could_not_run P6c "the token cloning guest ${id}" "${said}"
    done

    said=$(attach 101)
    record P6c "hostpci with neither right" "${said}"
    grant /pool/hw hwtype
    said=$(attach 101)
    record P6c "hostpci without Mapping.Use" "${said}"
    revoke /pool/hw hwtype
    grant /mapping/pci hwmap
    said=$(attach 101)
    record P6c "hostpci without VM.Config.HWType" "${said}"
    grant /pool/hw hwtype
    said=$(task POST nodes/hw/qemu/101/config --data-urlencode "hostpci0=${card}")
    record P6c "a raw address, with both rights" "${said}"
    said=$(attach 101)
    record P6c "hostpci by mapping, with both rights" "${said}"

    step "P6d: start, and what the guest sees"
    revoke /mapping/pci hwmap
    said=$(start_guest 101)
    record P6d "start without Mapping.Use" "${said}"
    stop_guest 101
    grant /mapping/pci hwmap
    revoke /pool/hw hwtype
    said=$(start_guest 101)
    record P6d "start without VM.Config.HWType" "${said}"
    stop_guest 101
    revoke /mapping/pci hwmap
    said=$(start_guest 101)
    record P6d "start with neither right" "${said}"
    stop_guest 101
    grant /mapping/pci hwmap
    grant /pool/hw hwtype
    accel=KVM
    said=$(start_guest 101)
    if ! running 101; then
        record P6d "start under nested KVM" "${said}"
        try P6d "emulation for guest 101" qm set 101 --kvm 0
        try P6d "emulation for guest 102" qm set 102 --kvm 0
        accel=emulation
        said=$(start_guest 101)
    fi
    serial_client
    if running 101; then
        with=$(guest_pci 101)
        with_qemu=$(qemu_pci 101)
        driver=$(readlink "/sys/bus/pci/devices/${card}/driver")
        record P6d "the guest with the card (${accel}), its own devices" "${with:-no answer}"
        record P6d "QEMU's view of the guest with the card" "${with_qemu:-no answer}"
        without_said=$(start_guest 102)
        without='' without_qemu=''
        if running 102; then
            without=$(guest_pci 102)
            without_qemu=$(qemu_pci 102)
            stop_guest 102
        fi
        record P6d "the same guest without the card, its own devices" "${without:-no answer: ${without_said}}"
        record P6d "QEMU's view of the guest without the card" "${without_qemu:-no answer}"
        case ${with} in
            *"GUEST-PCI 0x$1:0x$2"*)
                case ${without} in
                    *"GUEST-PCI 0x$1:0x$2"*) verdict="NOT PROVEN: the guest without the card lists it too" ;;
                    "GUEST-PCI 0x"*) verdict="the guest sees the card, and not without it" ;;
                    *) verdict="" ;;
                esac
                ;;
            "GUEST-PCI 0x"*) verdict="NOT SEEN: the guest listed its devices and the card is not among them" ;;
            *) verdict="" ;;
        esac
        if [ -n "${verdict}" ]; then
            record P6d "card $1:$2 passed through" "${verdict}; node driver ${driver##*/}"
        else
            could_not_run P6d "card $1:$2 passed through" "a guest's serial console gave no device list"
        fi
    else
        record P6d "the guest with the card (${accel})" "${said}; $(dmesg | grep -i vfio | tail -n 4)"
    fi

    step "P6e: a second guest on the taken device"
    running 101 || said=$(start_guest 101)
    if running 101; then
        said=$(task POST nodes/hw/qemu/102/config --data-urlencode "hostpci0=mapping=gpu,pcie=1")
        record P6e "configuring a second guest with the taken mapping" "${said}"
        said=$(start_guest 102)
        record P6e "starting it" "${said}"
        stop_guest 102
        stop_guest 101
        if running 101; then
            could_not_run P6e "starting it once the first stopped" "the first guest did not stop"
        else
            said=$(start_guest 102)
            record P6e "starting it once the first stopped" "${said}"
        fi
    else
        could_not_run P6e "a second guest on the taken device" "the first guest does not run: ${said}"
    fi
    [ ! -e "${work}/hardware-proof.broken" ]
}

# ---- P5 ----
ns=e2e-hwproof
template_hook=local:snippets/hwproof.sh

workload() { KUBECONFIG="${work}/web" kubectl "$@"; }
pve_json() { pve pvesh get "$@" --output-format json; }
machines() {
    kubectl -n "${ns}" get machines -l cluster.x-k8s.io/cluster-name=web,cluster.x-k8s.io/deployment-name -o json |
        jq -r '[.items[].metadata.name] | sort | join(" ")'
}
worker_vms() {
    pve_json /cluster/resources --type vm |
        jq -r --arg p "/${ns}." '[.[] | select((.pool // "" | contains($p)) and (.name | contains("-md-0-")))] | map("\(.name):\(.vmid):\(.status)") | join(" ")'
}
word_total() {
    # shellcheck disable=SC2086 # counted by word.
    set -- $1
    echo "$#"
}
workers_ready() {
    n=$(workload get nodes -l node.cluster.x-k8s.io/pool=autoscaled -o json 2> /dev/null |
        jq '[.items[] | select(.status.conditions[] | select(.type == "Ready" and .status == "True"))] | length')
    [ "${n}" = "$1" ]
}
node_memory() { set_variable web workerMachine "{\"cores\": 2, \"memoryMiB\": $1, \"diskGiB\": 20}"; }
gone() {
    for old_name in $1; do
        case " $(machines) " in
            *" ${old_name} "*) return 1 ;;
            *) ;;
        esac
    done
}
rolled() { gone "$1" && workers_ready 1; }
refuse() {
    kubectl apply -f - << EOF
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: hwproof}
spec:
  matchConstraints:
    resourceRules:
      - {apiGroups: [infrastructure.cluster.x-k8s.io], apiVersions: ["*"], operations: [CREATE], resources: [proxmoxmachines]}
  validations:
    - expression: "object.metadata.namespace != '${ns}' || !object.metadata.name.contains('-md-0-')"
      message: no free gpu on any usable host
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: hwproof}
spec:
  policyName: hwproof
  validationActions: [Deny]
EOF
    sleep 30
}
allow() { kubectl delete validatingadmissionpolicybinding/hwproof validatingadmissionpolicy/hwproof --ignore-not-found; }
warnings() {
    kubectl -n "${ns}" get events -o json |
        jq -r '[.items[] | select(.type == "Warning" and (.involvedObject.kind | test("Machine")))] | group_by(.reason) |
            map("\(.[0].involvedObject.kind) \(.[0].reason) x\(map(.count // .series.count // 1) | add): \(.[-1].message[0:220])") | join(" | ")'
}
named() {
    kubectl -n "${ns}" get "$1" -o json | jq -r '[.items[].metadata.name | select(contains("-md-0-"))] | join(" ")'
}
orphan_disks() {
    vmids=$(pve_json /cluster/resources --type vm | jq -c '[.[].vmid]')
    pve_json "/nodes/pve/storage/${KUBEHENGE_E2E_STORAGE}/content" |
        jq -r --argjson ids "${vmids}" '[.[] | select(.vmid != null and (.vmid | tonumber) as $v | $ids | index($v) == null) | .volid] | join(" ")'
}
ready_again() {
    started=$(date +%s)
    if within "$3" workers_ready "$4"; then
        took=$(since "${started}")
        record "$1" "$2" "${4} workers Ready after ${took} s"
    else
        seen=$(machines)
        record "$1" "$2" "NOT Ready within $3 s; machines: ${seen}"
    fi
}

p5a() {
    within 600 workers_ready 1 || fail "no ready worker to begin with"
    old=$(machines)
    node_memory 2112
    started=$(date +%s) most_machines=0 most_vms=0 together=no
    until rolled "${old}"; do
        now=$(machines)
        vms=$(worker_vms)
        total=$(word_total "${now}")
        [ "${total}" -le "${most_machines}" ] || most_machines=${total}
        total=$(word_total "${vms}")
        [ "${total}" -le "${most_vms}" ] || most_vms=${total}
        case " ${now} " in
            *" ${old} "*) [ "${now}" = "${old}" ] || together=yes ;;
            *) ;;
        esac
        took=$(since "${started}")
        printf '%s s: machines [%s] VMs [%s]\n' "${took}" "${now}" "${vms}"
        [ "${took}" -lt 600 ] || break
        sleep 3
    done
    took=$(since "${started}")
    new=$(machines)
    record P5a "a rollout with maxSurge 0" "old [${old}] new [${new}]; most worker machines at once ${most_machines}, most worker VMs ${most_vms}, old and new together: ${together}; ${took} s"
}

p5b() {
    within 600 workers_ready 1 || fail "no ready worker to begin with"
    old=$(machines)
    refuse
    node_memory 2176
    started=$(date +%s)
    took=0
    while [ "${took}" -lt 180 ]; do
        sleep 20
        took=$(since "${started}")
        now=$(machines)
        vms=$(worker_vms)
        printf '%s s: machines [%s] VMs [%s]\n' "${took}" "${now}" "${vms}"
    done
    vms=$(worker_vms)
    pms=$(named proxmoxmachines)
    claims=$(named ipaddressclaims.ipam.cluster.x-k8s.io)
    boot=$(named kthreesconfigs)
    disks=$(orphan_disks)
    now=$(machines)
    said=$(warnings)
    record P5b "left after 180 s of refused creates (API server refuses the ProxmoxMachine, as the design's webhook would; old [${old}])" \
        "machines [${now}] proxmoxmachines [${pms}] VMs [${vms}] claims [${claims}] bootstrap configs [${boot}] disks without a VM [${disks}]"
    record P5b "Cluster API's retries" "${said:-no warning event}"
    kubectl -n kubehenge-system logs deployment/capi-controller-manager --tail=5 2> /dev/null || true
    allow
    ready_again P5b "after allowing creates" 900 1
}

unhook() {
    for id in $(pve_json /cluster/resources --type vm | jq -r '.[] | select(.template == 1) | .vmid'); do
        pve qm set "${id}" --delete hookscript > /dev/null 2>&1 || true
    done
}
hooked_vm() {
    vm=$(worker_vms)
    [ -n "${vm}" ] || return 1
    id=$(printf '%s' "${vm}" | cut -d: -f2)
    pve qm config "${id}" 2> /dev/null | grep -q '^hookscript:'
}

p5d() {
    within 600 workers_ready 1 || fail "no ready worker to begin with"
    trap unhook EXIT
    # shellcheck disable=SC2016 # the hook expands it.
    pve sh -c 'mkdir -p /var/lib/vz/snippets && printf "%s\n" "#!/bin/sh" "[ \"\$2\" != pre-start ] || { echo \"PCI device gpu already in use by VMID 100\" >&2; exit 1; }" > /var/lib/vz/snippets/hwproof.sh && chmod +x /var/lib/vz/snippets/hwproof.sh'
    for id in $(pve_json /cluster/resources --type vm | jq -r '.[] | select(.template == 1) | .vmid'); do
        pve qm set "${id}" --hookscript "${template_hook}"
    done
    node_memory 2240
    if ! within 420 hooked_vm; then
        said=$(warnings)
        seen=$(worker_vms)
        record P5d "a create with a pre-start hook on the template" "no VM carried the hook; VMs [${seen}]; ${said}"
        return 0
    fi
    sleep 180
    id=$(worker_vms | cut -d: -f2)
    tries=$(pve_json /nodes/pve/tasks --vmid "${id}" --typefilter qmstart --errors 1 --limit 100 | jq -r '"\(length) failed starts, last: \(.[0].status // "none")"')
    seen=$(worker_vms)
    now=$(machines)
    said=$(kubectl -n "${ns}" get proxmoxmachines -o json | jq -r '[.items[] | select(.metadata.name | contains("-md-0-")) | .status.conditions[]? | select(.status != "True") | "\(.type) \(.reason): \(.message[0:200])"] | join(" | ")')
    record P5d "Proxmox VE refuses the start (pre-start hook, 180 s)" "${tries}; VM [${seen}] machine [${now}]; ${said}"
    unhook
    pve qm set "${id}" --delete hookscript
    ready_again P5d "the same machine once starts are allowed" 420 1
    if ! workers_ready 1; then
        kubectl -n "${ns}" delete machines -l cluster.x-k8s.io/cluster-name=web,cluster.x-k8s.io/deployment-name --wait=false
        ready_again P5d "after deleting the stuck machine" 600 1
    fi
}

pool_replicas() {
    kubectl -n "${ns}" get machinedeployments -l cluster.x-k8s.io/cluster-name=web -o json | jq -r '.items[0].spec.replicas'
}

p5c() {
    within 600 workers_ready 1 || fail "no ready worker to begin with"
    pools=$(kubectl -n "${ns}" get cluster/web -o json | jq -c '.spec.topology.workers.machineDeployments | map(del(.replicas) |
        .metadata.annotations = {"cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size": "1",
            "cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": "2",
            "cluster.x-k8s.io/autoscaling-options-maxnodeprovisiontime": "4m0s"})')
    webhook_retried kubectl -n "${ns}" patch cluster/web --type=merge -p "{\"spec\":{\"topology\":{\"workers\":{\"machineDeployments\":${pools}}}}}"
    name="${ns}-web-$(printf '%s/web' "${ns}" | sha256sum | cut -c 1-8)"
    until_true 600 "the autoscaler's Deployment" kubectl -n kubehenge-autoscaler get "deployment/${name}" -o name
    kubectl -n kubehenge-autoscaler rollout status "deployment/${name}" --timeout=10m
    refuse
    new_namespace workload e2e-autoscaler
    workload -n e2e-autoscaler apply -f - << EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: load}
spec:
  replicas: 2
  selector:
    matchLabels: {app: load}
  template:
    metadata:
      labels: {app: load}
    spec:
      nodeSelector:
        node.cluster.x-k8s.io/pool: autoscaled
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        seccompProfile: {type: RuntimeDefault}
      containers:
        - name: pause
          image: ${pause_image}
          resources:
            requests: {cpu: 100m, memory: 1Gi}
          securityContext:
            allowPrivilegeEscalation: false
            capabilities: {drop: [ALL]}
EOF
    started=$(date +%s) last='' timeline='' took=0
    while [ "${took}" -lt 600 ]; do
        took=$(since "${started}")
        replicas=$(pool_replicas)
        now=$(machines)
        total=$(word_total "${now}")
        state="asks ${replicas}, has ${total}"
        [ "${state}" = "${last}" ] || timeline="${timeline} [${took} s ${state}]"
        last=${state}
        sleep 10
    done
    said=$(kubectl -n kubehenge-autoscaler logs "deployment/${name}" | grep -iE 'provision|backoff|back.?off|unregistered|Scale-up: setting|Failed' | grep -v '^I.*Skipping' | tail -n 30 || true)
    printf '%s\n' "${said}"
    record P5c "the autoscaler while creates are refused (provision time cut to 4m for the proof)" "${timeline}"
    seen=$(printf '%s\n' "${said}" | grep -iE 'backoff|back.?off|unregistered|Disabling|max node provision|timed out' | tail -n 4 | cut -c 1-200 || true)
    record P5c "what the autoscaler logged" "${seen:-no backoff line, see the test log}"
    allow
    ready_again P5c "the autoscaler growing once creates are allowed" 720 2
}

p5() {
    : "${KUBECONFIG:?}" "${KUBEHENGE_E2E_ADDRESSES:?}" "${KUBEHENGE_E2E_ENDPOINT:?}" "${KUBEHENGE_E2E_VERSION:?}"
    : "${KUBEHENGE_E2E_BRIDGE:?}" "${KUBEHENGE_E2E_PREFIX:?}" "${KUBEHENGE_E2E_GATEWAY:?}" "${KUBEHENGE_E2E_DNS:?}" "${KUBEHENGE_E2E_STORAGE:?}"
    step "P5: a k3s cluster with one pool of one worker, maxSurge 0"
    kubectl create namespace "${ns}"
    addresses=$(printf '%s' "${KUBEHENGE_E2E_ADDRESSES}" | jq -R 'split(",")')
    dns_servers=$(printf '%s' "${KUBEHENGE_E2E_DNS}" | jq -R 'split(",")')
    release_mirror=$(release_mirror_variable)
    cat > "${work}/hwproof-cluster.yaml" << EOF
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: ${ns}
spec:
  topology:
    classRef:
      name: kubehenge-k3s
      namespace: kubehenge-system
    version: ${KUBEHENGE_E2E_VERSION}
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: worker
          name: md-0
          replicas: 1
          rollout:
            strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 0, maxUnavailable: 1}}
          metadata:
            labels:
              node.cluster.x-k8s.io/pool: autoscaled
    variables:
${own_registry}
      - name: controlPlaneEndpoint
        value: ${KUBEHENGE_E2E_ENDPOINT}
      - name: network
        value:
          bridge: ${KUBEHENGE_E2E_BRIDGE}
          addresses: ${addresses}
          prefix: ${KUBEHENGE_E2E_PREFIX}
          gateway: ${KUBEHENGE_E2E_GATEWAY}
          dnsServers: ${dns_servers}
      - name: storage
        value: ${KUBEHENGE_E2E_STORAGE}
      - name: controlPlaneMachine
        value: {cores: ${KUBEHENGE_E2E_CONTROL_PLANE_CORES:-3}, memoryMiB: ${KUBEHENGE_E2E_CONTROL_PLANE_MEMORY:-5120}}
      - name: workerMachine
        value: {cores: 2, memoryMiB: 2048, diskGiB: 20}
      - name: autoscaler
        value: {scaleDownUnneededMinutes: 10, scaleDownDelayAfterAddMinutes: 10}
${release_mirror}
EOF
    status=0
    webhook_retried kubectl apply -f "${work}/hwproof-cluster.yaml" || status=$?
    [ "${status}" -ne 0 ] || kubectl -n "${ns}" wait --for=condition=Available cluster/web --timeout=20m || status=$?
    if [ "${status}" -ne 0 ]; then
        kubectl -n "${ns}" get machines,proxmoxmachines -o yaml || true
        could_not_run P5 "the cluster" "it did not become available"
        return 0
    fi
    kubectl -n "${ns}" get secret web-kubeconfig -o jsonpath='{.data.value}' | base64 -d > "${work}/web"
    prove P5a p5a 720
    allow
    prove P5b p5b 1200
    allow
    prove P5d p5d 1500
    allow
    prove P5c p5c 1800
    allow
}

case ${part} in
    p6)
        { timeout -k 30 1800 sh "$0" p6-run "${work}" 2>&1 || echo "$?" > "${work}/p6.status"; } | tee "${work}/p6.log"
        status=0
        [ ! -e "${work}/p6.status" ] || read -r status < "${work}/p6.status"
        grep '^PROOF ' "${work}/hardware-proof-node.log" >> "${out}" 2> /dev/null || true
        [ "${status}" -eq 0 ] || could_not_run P6 "the passthrough" "stopped (exit ${status}), last: $(grep -v '^PROOF ' "${work}/p6.log" | tail -n 4)"
        pve qm stop "${node_vm}" > /dev/null 2>&1 || true
        pve qm destroy "${node_vm}" --purge > /dev/null 2>&1 || true
        pve sh -c 'rm -f /var/lib/vz/debian-13-generic-*.qcow2 /var/lib/vz/cirros.img' || true
        [ ! -e "${work}/hardware-proof.broken" ] || fail "a proof could not run"
        ;;
    p6-run) p6 ;;
    node-install) node_install "${work}" ;;
    node-proof) node_proof ;;
    p5)
        p5
        cat "${out}"
        [ ! -e "${work}/hardware-proof.broken" ] || fail "a proof could not run"
        ;;
    p5a) p5a ;;
    p5b) p5b ;;
    p5c) p5c ;;
    p5d) p5d ;;
    *) fail "no part ${part}" ;;
esac
