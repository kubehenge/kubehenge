#!/bin/sh
set -eu

files=$(dirname "$(dirname "$0")")
distribution=$1
kubernetes=${2:-}

for key in "${files}"/keys/*.asc; do
    install -D -m 0644 "${key}" "/etc/pki/rpm-gpg/kubehenge-$(basename "${key}")"
    rpm --import "${key}"
done
for repo in "${files}"/repos/*.repo; do
    install -m 0644 "${repo}" "/etc/zypp/repos.d/kubehenge-$(basename "${repo}")"
done
# The snapshot's /var and trust store are the running root's, so the authority is trusted here again.
if [ -f "${files}/proxy/ca.crt" ]; then
    install -D -m 0644 "${files}/proxy/ca.crt" /etc/pki/trust/anchors/kubehenge-proxy.crt
    update-ca-certificates
fi

packages="chrony container-selinux curl gawk tar"
case "${distribution}" in
    kubeadm)
        version=${kubernetes#v}
        packages="${packages} containerd runc kubelet=${version} kubeadm=${version} kubectl=${version} cri-tools iptables"
        ;;
    rke2) packages="${packages} rke2-selinux iptables" ;;
    k3s) packages="${packages} k3s-selinux" ;;
    *)
        echo "node.sh: no such distribution: ${distribution}" >&2
        exit 1
        ;;
esac
had_patch=true
if ! rpm -q patch > /dev/null 2>&1; then
    had_patch=false
    packages="${packages} patch"
fi
# shellcheck disable=SC2086 # one word per package
zypper --non-interactive install --no-recommends ${packages}
sh "${files}/node/cloud-init.sh" opensuse
[ "${had_patch}" = true ] || rpm -e patch
rm -f /etc/zypp/repos.d/kubehenge-*.repo /etc/pki/rpm-gpg/kubehenge-*.asc
zypper --non-interactive clean --all

if [ -f /etc/sysconfig/qemu-ga ]; then
    sed -i '/^FILTER_RPC_ARGS=/s/--allow-rpcs=/--allow-rpcs=guest-exec,guest-exec-status,guest-file-open,guest-file-read,guest-file-close,/' /etc/sysconfig/qemu-ga
fi
install -D -m 0644 "${files}/node/kubehenge-qga.cil" /usr/share/kubehenge/kubehenge-qga.cil
semodule -i /usr/share/kubehenge/kubehenge-qga.cil
install -D -m 0644 "${files}/node/kubehenge-calico.cil" /usr/share/kubehenge/kubehenge-calico.cil
semodule -i /usr/share/kubehenge/kubehenge-calico.cil
printf 'd /var/lib/calico 0755 root root -\n' > /usr/lib/tmpfiles.d/kubehenge-calico.conf
install -D -m 0755 "${files}/node/boot-log.sh" /usr/libexec/kubehenge/boot-log
install -m 0644 "${files}/node/kubehenge-boot-log.service" "${files}/node/kubehenge-boot-log.timer" /usr/lib/systemd/system/

mkdir -p /usr/lib/systemd/system-preset
printf 'enable qemu-guest-agent.service\nenable kubehenge-boot-log.timer\nenable chronyd.service\n' > /usr/lib/systemd/system-preset/80-kubehenge.preset
systemctl preset qemu-guest-agent kubehenge-boot-log.timer chronyd

systemctl mask transactional-update.timer rebootmgr.service

mkdir -p /usr/lib/systemd/journald.conf.d
printf '[Journal]\nStorage=persistent\n' > /usr/lib/systemd/journald.conf.d/50-kubehenge.conf

if [ "${distribution}" = kubeadm ]; then
    sh "${files}/node/kubeadm.sh"
fi
if [ -f "${files}/proxy/down.sh" ]; then
    sh "${files}/proxy/down.sh"
fi
rm -rf "${files}"
