#!/bin/sh
set -eu

files=$(dirname "$(dirname "$0")")

printf 'overlay\nbr_netfilter\nnf_conntrack\n' > /usr/lib/modules-load.d/kubernetes.conf
# kubeadm's preflight refuses an IPv6 or dual-stack node whose default IPv6 forwarding is off.
# NetworkManager takes router advertisements itself, so forwarding costs a node no address.
printf '%s\n' 'net.ipv4.ip_forward = 1' 'net.ipv6.conf.all.forwarding = 1' 'net.ipv6.conf.default.forwarding = 1' \
    'net.bridge.bridge-nf-call-iptables = 1' 'net.bridge.bridge-nf-call-ip6tables = 1' > /usr/lib/sysctl.d/90-kubernetes.conf

mkdir -p /etc/containerd
# containerd 2's transfer service never cancels a pull stalled before its first byte.
# A registry mirror's hosts.toml is read only where config_path names its folder.
containerd config default |
    sed -e 's/SystemdCgroup = false/SystemdCgroup = true/' -e 's/enable_selinux = false/enable_selinux = true/' \
        -e 's/use_local_image_pull = false/use_local_image_pull = true/' \
        -e "s#config_path = [\"'][\"']#config_path = '/etc/containerd/certs.d'#" > /etc/containerd/config.toml
grep -q 'SystemdCgroup = true' /etc/containerd/config.toml
grep -q 'enable_selinux = true' /etc/containerd/config.toml
grep -q 'certs.d' /etc/containerd/config.toml || {
    echo "containerd's configuration names no registry hosts folder" >&2
    exit 1
}
printf 'runtime-endpoint: unix:///run/containerd/containerd.sock\nimage-endpoint: unix:///run/containerd/containerd.sock\n' \
    > /etc/crictl.yaml
install -D -m 0755 "${files}/node/images.sh" /usr/libexec/kubehenge/images
install -D -m 0755 "${files}/node/sigstore-root.sh" /usr/libexec/kubehenge/sigstore-root.sh
install -D -m 0644 "${files}/node/sigstore-trusted-root.json" /usr/libexec/kubehenge/sigstore-trusted-root.json

# SELinux lets no confined container touch the types of /etc/kubernetes and /var/lib/etcd, so
# the control plane's static pods run as spc_t.
mkdir -p /etc/kubernetes/patches
for component in etcd kube-apiserver kube-controller-manager kube-scheduler; do
    printf 'spec:\n  securityContext:\n    seLinuxOptions:\n      type: spc_t\n' \
        > "/etc/kubernetes/patches/${component}+strategic.yaml"
done

chmod 0600 /usr/lib/systemd/system/kubelet.service /usr/lib/systemd/system/kubelet.service.d/*.conf

printf 'enable containerd.service\nenable kubelet.service\n' >> /usr/lib/systemd/system-preset/80-kubehenge.preset
systemctl preset containerd kubelet
