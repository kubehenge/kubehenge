#!/bin/sh
set -eu
manifest=/etc/kubernetes/manifests/kube-vip.yaml
[ -f /run/kubeadm/kubeadm.yaml ] || exit 0
case "${1:-}" in
    init)
        # admin.conf has no rights yet while kubeadm init runs (kube-vip/kube-vip#684).
        sed -i 's#path: /etc/kubernetes/admin.conf#path: /etc/kubernetes/super-admin.conf#' "${manifest}"
        ;;
    done)
        # A kubelet restarted by kubeadm init misses the removal of a static pod whose manifest changes,
        # so the manifest is changed while the kubelet is stopped.
        old=$(crictl ps -q --state running --name '^kube-vip$')
        systemctl stop kubelet
        sed -i 's#path: /etc/kubernetes/super-admin.conf#path: /etc/kubernetes/admin.conf#' "${manifest}"
        systemctl start kubelet
        tries=180
        while :; do
            gone=true
            if [ -n "${old}" ] && crictl ps -q --state running --name '^kube-vip$' | grep -qxF "${old}"; then
                gone=false
            fi
            if [ "${gone}" = true ] &&
                kubectl --kubeconfig=/etc/kubernetes/admin.conf --request-timeout=5s get --raw=/readyz > /dev/null 2>&1; then
                break
            fi
            tries=$((tries - 1))
            if [ "${tries}" -eq 0 ]; then
                echo "kube-vip has not taken the control-plane endpoint over on admin.conf" >&2
                exit 1
            fi
            sleep 1
        done
        ;;
    *)
        echo "usage: $0 init|done" >&2
        exit 2
        ;;
esac
