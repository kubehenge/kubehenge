#!/bin/sh
# Makes the family's minimal bootable image a node of one distribution, as one layer of its build:
# the packages a node needs, from the bake's medium, which holds them as their publishers signed
# them, and what Kubehenge and Cluster API reach the node with. The bake's files are mounted beside it.
#
#   node.sh <distribution> [<Kubernetes version>]
set -eu

files=$(dirname "$(dirname "$0")")
distribution=$1

# The medium's repository, in a directory of its own, is the only one dnf reads: the image keeps the
# family's files as they are, and its packages only a new build changes. The medium is the
# builder's, mounted into this build (offline.sh).
# shellcheck source=pkg/templates/el/medium.sh
. "${files}/el/medium.sh"
repos=$(mktemp -d)
medium_repository "${repos}"

# What the node installs (elimage.go), which the medium holds with everything it needs.
wanted=$(cat "${files}/el/packages")
# shellcheck disable=SC2086 # one word per package
set -- ${wanted}
# patch carries cloud-init's fixes (node/cloud-init.sh), and goes again unless the image had it.
fips=false
[ ! -e "${files}/fips" ] || fips=true
had_patch=true
if ! rpm -q patch > /dev/null 2>&1; then
    had_patch=false
fi
dnf -y install --setopt=reposdir="${repos}" --setopt=install_weak_deps=False "$@"
sh "${files}/node/cloud-init.sh" rhel
[ "${had_patch}" = true ] || rpm -e patch
dnf clean all
rm -rf "${repos}"
# The chart writes a cluster's time servers and the host clock source into /etc/chrony.d, which the
# family's chrony.conf does not read.
grep -Eq '^(include|confdir)[[:space:]]+/etc/chrony\.d' /etc/chrony.conf ||
    printf '\nconfdir /etc/chrony.d\n' >> /etc/chrony.conf
mkdir -p /etc/chrony.d
rm -rf /var/cache/* /var/log/* /var/lib/dnf

# guest-exec and the reading of files, which the family's agent refuses by default, and the policy
# that has what guest-exec starts run as from a root shell rather than confined to the agent's own
# domain, and lets the agent read the boot log (node/boot-log.sh) and cloud-init's output.
agent_rpcs=guest-exec,guest-exec-status,guest-file-open,guest-file-read,guest-file-close
sed -i "/^FILTER_RPC_ARGS=/s/--allow-rpcs=/--allow-rpcs=${agent_rpcs},/" /etc/sysconfig/qemu-ga
grep -q -- "--allow-rpcs=${agent_rpcs}," /etc/sysconfig/qemu-ga
install -D -m 0644 "${files}/node/kubehenge-qga.cil" /usr/share/kubehenge/kubehenge-qga.cil
semodule -i /usr/share/kubehenge/kubehenge-qga.cil
install -D -m 0644 "${files}/node/kubehenge-calico.cil" /usr/share/kubehenge/kubehenge-calico.cil
semodule -i /usr/share/kubehenge/kubehenge-calico.cil
printf 'd /var/lib/calico 0755 root root -\n' > /usr/lib/tmpfiles.d/kubehenge-calico.conf
install -D -m 0644 "${files}/node/cloud.cfg" /etc/cloud/cloud.cfg.d/90-kubehenge.cfg
install -D -m 0755 "${files}/node/boot-log.sh" /usr/libexec/kubehenge/boot-log
install -m 0644 "${files}/node/kubehenge-boot-log.service" "${files}/node/kubehenge-boot-log.timer" /usr/lib/systemd/system/

mkdir -p /usr/lib/bootc/install /usr/lib/bootc/kargs.d
printf '[install]\nroot-fs-type = "xfs"\n' > /usr/lib/bootc/install/20-kubehenge.toml
# Proxmox VE's console for Kubehenge's VMs is their serial port. The family's kernels keep pressure
# stall information off unless asked, which the kubelet's pressure metrics read, and which tells a
# node short of memory, CPU or IO from a slow one.
printf 'kargs = ["console=tty0", "console=ttyS0,115200n8", "psi=1"]\n' > /usr/lib/bootc/kargs.d/10-kubehenge.toml
if [ "${fips}" = true ]; then
    # FIPS mode as the family sets it in image mode: the kernel's argument, which bootc installs with
    # the image, and the policy every crypto library reads. The image's initramfs has dracut's fips
    # module, which checks the kernel's integrity at boot.
    printf 'kargs = ["fips=1"]\n' > /usr/lib/bootc/kargs.d/20-kubehenge-fips.toml
    update-crypto-policies --no-reload --set FIPS
    # Without kubehenge-fips-boot (el/fips-module-setup.sh), the fips module finds no checksum of
    # the kernel and powers the node off. The initramfs is made again to hold it.
    module=/usr/lib/dracut/modules.d/99kubehenge-fips-boot
    install -D -m 0755 "${files}/el/fips-module-setup.sh" "${module}/module-setup.sh"
    install -m 0755 "${files}/el/fips-boot.sh" "${module}/kubehenge-fips-boot.sh"
    install -m 0755 "${files}/el/fips-unboot.sh" "${module}/kubehenge-fips-unboot.sh"
    kernel=$(cd /usr/lib/modules && echo *)
    DRACUT_NO_XATTR=1 dracut --force --no-hostonly --add kubehenge-fips-boot \
        "/usr/lib/modules/${kernel}/initramfs.img" "${kernel}"
fi

# A clone's first boot, with its new machine ID, applies the presets again, and the family's end in
# disabling every service they do not name.
mkdir -p /usr/lib/systemd/system-preset
# A node takes its updates as a new build of its template, which its cluster rolls out, its
# bootloader included: this file sorts before the base image's 85-bootc-bootloader-update.preset.
printf 'enable qemu-guest-agent.service\nenable kubehenge-boot-log.timer\nenable chronyd.service\ndisable bootloader-update.service\n' > /usr/lib/systemd/system-preset/80-kubehenge.preset
systemctl preset qemu-guest-agent kubehenge-boot-log.timer chronyd bootloader-update.service
# Nor does it fetch bootc's or the firmware's updates; fwupd cannot go, since shim needs it.
systemctl mask bootc-fetch-apply-updates.timer fwupd-refresh.timer

# The image has no /var/log/journal, so the journal would stay in memory and go with each reboot;
# the CIS benchmarks ask for it on disk, and kube-bench reads it there.
mkdir -p /usr/lib/systemd/journald.conf.d
printf '[Journal]\nStorage=persistent\n' > /usr/lib/systemd/journald.conf.d/50-kubehenge.conf

if [ "${distribution}" = rke2 ]; then
    # /opt is in /var on RKE2's images (elimage.go), where RKE2 would make the CNI plugins'
    # directory itself, with /var/opt's label. Made at every boot before RKE2 starts, it is labelled
    # for the containers that install the plugins, and what they install there takes its label.
    install -D -m 0644 "${files}/node/kubehenge-cni.cil" /usr/share/kubehenge/kubehenge-cni.cil
    semodule -i /usr/share/kubehenge/kubehenge-cni.cil
    printf 'd /var/opt/cni/bin 0755 root root -\n' > /usr/lib/tmpfiles.d/kubehenge-cni.conf
    # The image keeps its system users in /usr/lib for nss-altfiles, an etcd user among them, while
    # RKE2 looks up the one its CIS profile runs etcd as in /etc alone.
    for db in passwd group; do
        if grep -q '^etcd:' "/usr/lib/${db}"; then
            grep '^etcd:' "/usr/lib/${db}" >> "/etc/${db}"
            sed -i '/^etcd:/d' "/usr/lib/${db}"
        fi
    done
    install -D -m 0755 "${files}/node/rke2-start.sh" /usr/libexec/kubehenge/rke2-start
    install -m 0644 "${files}/node/kubehenge-rke2.service" /usr/lib/systemd/system/
    printf 'enable kubehenge-rke2.service\n' >> /usr/lib/systemd/system-preset/80-kubehenge.preset
    systemctl preset kubehenge-rke2.service
fi

if [ "${distribution}" = kubeadm ]; then
    # kubeadm's packages install the CNI plugins into /opt, which stays in the read-only image; the
    # cluster's CNI installs its own beside them, in an overlay that ostree keeps in /var.
    printf 'enable ostree-state-overlay@.service opt\n' >> /usr/lib/systemd/system-preset/80-kubehenge.preset
    systemctl enable ostree-state-overlay@opt.service
    sh "${files}/node/kubeadm.sh"
fi
