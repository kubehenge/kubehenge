#!/bin/sh
set -eu

files=$(dirname "$(dirname "$0")")
distribution=$1

# shellcheck source=pkg/templates/el/medium.sh
. "${files}/el/medium.sh"
repos=$(mktemp -d)
medium_repository "${repos}"

wanted=$(cat "${files}/el/packages")
# shellcheck disable=SC2086 # one word per package
set -- ${wanted}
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
grep -Eq '^(include|confdir)[[:space:]]+/etc/chrony\.d' /etc/chrony.conf ||
    printf '\nconfdir /etc/chrony.d\n' >> /etc/chrony.conf
mkdir -p /etc/chrony.d
rm -rf /var/cache/* /var/log/* /var/lib/dnf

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
# The family's kernels keep pressure stall information, which the kubelet reads, off unless asked.
printf 'kargs = ["console=tty0", "console=ttyS0,115200n8", "psi=1"]\n' > /usr/lib/bootc/kargs.d/10-kubehenge.toml
if [ "${fips}" = true ]; then
    printf 'kargs = ["fips=1"]\n' > /usr/lib/bootc/kargs.d/20-kubehenge-fips.toml
    update-crypto-policies --no-reload --set FIPS
    # Without kubehenge-fips-boot (el/fips-module-setup.sh), the fips module finds no checksum of
    # the kernel and powers the node off.
    module=/usr/lib/dracut/modules.d/99kubehenge-fips-boot
    install -D -m 0755 "${files}/el/fips-module-setup.sh" "${module}/module-setup.sh"
    install -m 0755 "${files}/el/fips-boot.sh" "${module}/kubehenge-fips-boot.sh"
    install -m 0755 "${files}/el/fips-unboot.sh" "${module}/kubehenge-fips-unboot.sh"
    kernel=$(cd /usr/lib/modules && echo *)
    DRACUT_NO_XATTR=1 dracut --force --no-hostonly --add kubehenge-fips-boot \
        "/usr/lib/modules/${kernel}/initramfs.img" "${kernel}"
fi

mkdir -p /usr/lib/systemd/system-preset
printf 'enable qemu-guest-agent.service\nenable kubehenge-boot-log.timer\nenable chronyd.service\ndisable bootloader-update.service\n' > /usr/lib/systemd/system-preset/80-kubehenge.preset
systemctl preset qemu-guest-agent kubehenge-boot-log.timer chronyd bootloader-update.service
systemctl mask bootc-fetch-apply-updates.timer fwupd-refresh.timer

mkdir -p /usr/lib/systemd/journald.conf.d
printf '[Journal]\nStorage=persistent\n' > /usr/lib/systemd/journald.conf.d/50-kubehenge.conf

if [ "${distribution}" = rke2 ]; then
    # /opt is in /var, so RKE2 would make the CNI plugin directory with /var/opt's label. The policy and
    # tmpfiles.d label it for the containers that install the plugins.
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
    printf 'enable ostree-state-overlay@.service opt\n' >> /usr/lib/systemd/system-preset/80-kubehenge.preset
    systemctl enable ostree-state-overlay@opt.service
    sh "${files}/node/kubeadm.sh"
fi
