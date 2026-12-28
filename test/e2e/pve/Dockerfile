# A one-node Proxmox VE for the end-to-end tests, on the kernel of the machine running the container:
# Proxmox VE's packages on Debian 13 without Proxmox VE's kernel, systemd as PID 1, and VMs on the
# host's /dev/kvm. test/e2e/ci/up.sh builds and starts it; it is never published.
# An ARG, so that the last try of a build can name Google's mirror of Docker Hub (up.sh, e2e-image.yml).
ARG BASE_IMAGE=debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
FROM ${BASE_IMAGE}

ARG KEY_URL=https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
ARG KEY_SHA256=136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45
ENV DEBIAN_FRONTEND=noninteractive container=docker
# The pve-manager version the image is built for: the newest in the repository, which the cache key of
# the image names too (scripts/pve-version.sh). Required, so that no image holds another.
ARG PVE_VERSION

# The container runs on the host's kernel, so nothing may pull Proxmox VE's.
COPY no-kernel.pref /etc/apt/preferences.d/no-kernel.pref

SHELL ["/bin/bash", "-o", "errexit", "-o", "pipefail", "-c"]

# The tests are of the current Proxmox VE, and its repository keeps no older versions to pin to; the
# base image is pinned by digest.
# hadolint ignore=DL3008
RUN : "${PVE_VERSION:?build with --build-arg PVE_VERSION=<version>, as scripts/pve-version.sh prints}" \
    && apt-get update -qq \
    && apt-get install -y -qq --no-install-recommends ca-certificates curl \
    && curl -fsSL --proto '=https' --retry 8 --retry-all-errors -o /usr/share/keyrings/proxmox-archive-keyring.gpg "$KEY_URL" \
    && echo "$KEY_SHA256  /usr/share/keyrings/proxmox-archive-keyring.gpg" | sha256sum -c --quiet - \
    && printf '%s\n' 'Types: deb' 'URIs: http://download.proxmox.com/debian/pve' 'Suites: trixie' \
        'Components: pve-no-subscription' 'Signed-By: /usr/share/keyrings/proxmox-archive-keyring.gpg' \
        > /etc/apt/sources.list.d/pve-install-repo.sources \
    && echo 'postfix postfix/main_mailer_type select Local only' | debconf-set-selections \
    && echo 'postfix postfix/mailname string pve.e2e.internal' | debconf-set-selections \
    # The slim image leaves out everything under /usr/share/doc, where pve-manager keeps the appliance
    # index its install script reads and the keys pveam checks container templates with. The file
    # sorts after the image's own, so its rule comes last and wins.
    && echo 'path-include /usr/share/doc/pve-manager/*' > /etc/dpkg/dpkg.cfg.d/pve-manager \
    && apt-get update -qq \
    # pve-container for the appliance's LXC; openssh-server as on every node, because Proxmox VE
    # copies a volume (a CSI volume snapshot or clone) by piping it through SSH as root to the node
    # it goes to, this node too; e2fsprogs, which every full Debian has and pve-container leaves
    # undeclared, formats a container's disk on directory storage; ifupdown2 brings up the VMs'
    # bridge and dnsmasq answers their name lookups there; openssl for the appliance's installer and
    # jq and tcpdump for its test, which run on the node. proxmox-firewall, which pve-manager only recommends, is
    # the firewall on nftables: pve-firewall needs the legacy iptables tables and br_netfilter, which
    # runner kernels lack, and then applies no rule at all (test/e2e/ci/up.sh turns it on).
    && apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus kmod procps iproute2 \
        ifupdown2 iptables dnsmasq "pve-manager=${PVE_VERSION}" qemu-server pve-container pve-cluster postfix socat \
        openssh-server e2fsprogs openssl jq tcpdump tmux proxmox-firewall \
    # The version the cache key names, or the image would be cached under a key it does not match.
    && test "$(pveversion | cut -d/ -f1-2)" = "pve-manager/${PVE_VERSION}" \
    # Installing pve-manager adds the subscription-only repository, which answers 401 without a
    # subscription and fails every later apt-get update.
    && rm -f /etc/apt/sources.list.d/pve-enterprise.sources \
    # The image is cached from run to run, so its SSH host keys are made at each start instead.
    && rm -f /etc/ssh/ssh_host_* \
    && apt-get clean && rm -rf /var/lib/apt/lists/* /etc/machine-id /var/lib/dbus/machine-id

# systemd counts a container as one, and lxcfs's unit does not start inside one; containers then
# fail to start ("lxcfs not running?" from its mount hook).
COPY lxcfs.conf /etc/systemd/system/lxcfs.service.d/container.conf
COPY interfaces /etc/network/interfaces
COPY dnsmasq.conf /etc/dnsmasq.d/vmbr0.conf
COPY ssh-host-keys.service /etc/systemd/system/ssh-host-keys.service
# No watchdog to arm, the clock is the host's, and no getty or first-boot prompt has a terminal; the
# machine ID is made at each start. nftables.service would flush the rules the container runtime
# keeps in the container for its DNS, so the NAT is added beside them through iptables-nft, Debian's
# default; kernels built without the legacy tables have nothing else. sshd runs as a service of its
# own, as on a Proxmox VE node, not from its socket: creating or joining a Proxmox VE cluster reloads
# it as sshd.service, the name enabling the service gives it, and a reloaded sshd binds port 22
# itself, which the socket would hold. The socket is masked, since the first boot with a new machine
# ID applies the presets again, and they enable it.
RUN systemctl mask watchdog-mux.service nftables.service systemd-timesyncd.service getty.target \
        console-getty.service systemd-firstboot.service systemd-networkd-wait-online.service ssh.socket \
    && systemctl enable lxcfs.service dnsmasq.service ssh-host-keys.service ssh.service \
    && test -L /etc/systemd/system/sshd.service \
    && test "$(systemctl is-enabled ssh.socket)" = masked \
    && rm -f /etc/network/interfaces.new

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
