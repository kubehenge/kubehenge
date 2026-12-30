#!/bin/sh
# Sets up a node's containerd and kubelet for kubeadm, as Kubernetes' installation guide does, under
# SELinux enforcing, once their packages are in. Run by the family's node.sh, beside this file:
#
#   kubeadm.sh
set -eu

files=$(dirname "$(dirname "$0")")

# kube-proxy reads conntrack's settings when it starts, before anything else loads the module.
printf 'overlay\nbr_netfilter\nnf_conntrack\n' > /usr/lib/modules-load.d/kubernetes.conf
# kubeadm's preflight refuses an IPv6 or dual-stack node whose default IPv6 forwarding is off.
# NetworkManager takes router advertisements itself, so forwarding costs a node no address.
printf '%s\n' 'net.ipv4.ip_forward = 1' 'net.ipv6.conf.all.forwarding = 1' 'net.ipv6.conf.default.forwarding = 1' \
    'net.bridge.bridge-nf-call-iptables = 1' 'net.bridge.bridge-nf-call-ip6tables = 1' > /usr/lib/sysctl.d/90-kubernetes.conf

mkdir -p /etc/containerd
# containerd 2's transfer service never cancels a pull that stalls before its first byte, so every
# image behind it waits. Its local pull path cancels one after image_pull_progress_timeout and the
# kubelet retries. A containerd without the key (1.x) pulls locally already, and the sed leaves it.
# containerd reads a registry mirror's hosts.toml only where config_path names its folder, and its
# default names none, in 1.x's double quotes or 2.x's single ones.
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

# The control plane's static pods read the cluster's keys and kubeconfigs in /etc/kubernetes and
# keep etcd's data in /var/lib/etcd, which the policy gives types no confined container may touch,
# so they run as SELinux's super-privileged container type, as the kubelet itself is unconfined;
# every other pod stays confined. kubeadm takes these from the patches directory the cluster's
# class names.
mkdir -p /etc/kubernetes/patches
for component in etcd kube-apiserver kube-controller-manager kube-scheduler; do
    printf 'spec:\n  securityContext:\n    seLinuxOptions:\n      type: spc_t\n' \
        > "/etc/kubernetes/patches/${component}+strategic.yaml"
done

# The CIS benchmark asks for the kubelet's service files to be root's alone.
chmod 0600 /usr/lib/systemd/system/kubelet.service /usr/lib/systemd/system/kubelet.service.d/*.conf

# Beside the family's node.sh's preset, so that a clone's first boot keeps them enabled.
printf 'enable containerd.service\nenable kubelet.service\n' >> /usr/lib/systemd/system-preset/80-kubehenge.preset
systemctl preset containerd kubelet
