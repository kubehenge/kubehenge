ARG BASE_IMAGE=debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
FROM ${BASE_IMAGE}

ARG KEY_URL=https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
ARG KEY_SHA256=136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45
ENV DEBIAN_FRONTEND=noninteractive container=docker
ARG PVE_VERSION

COPY no-kernel.pref /etc/apt/preferences.d/no-kernel.pref

SHELL ["/bin/bash", "-o", "errexit", "-o", "pipefail", "-c"]

# Proxmox VE's repository keeps no older versions to pin to; the base image is pinned by digest.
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
    # The slim image leaves out /usr/share/doc, where pve-manager keeps the appliance index and the keys pveam checks templates with.
    && echo 'path-include /usr/share/doc/pve-manager/*' > /etc/dpkg/dpkg.cfg.d/pve-manager \
    && apt-get update -qq \
    && apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus kmod procps iproute2 \
        ifupdown2 iptables dnsmasq "pve-manager=${PVE_VERSION}" qemu-server pve-container pve-cluster postfix socat \
        openssh-server e2fsprogs openssl jq tcpdump proxmox-firewall \
    && test "$(pveversion | cut -d/ -f1-2)" = "pve-manager/${PVE_VERSION}" \
    # Installing pve-manager adds the subscription-only repository, which answers 401 and fails every later apt-get update.
    && rm -f /etc/apt/sources.list.d/pve-enterprise.sources \
    && rm -f /etc/ssh/ssh_host_* \
    && apt-get clean && rm -rf /var/lib/apt/lists/* /etc/machine-id /var/lib/dbus/machine-id

# systemd counts a container as one, and lxcfs's unit does not start inside one; containers then fail to start.
COPY lxcfs.conf /etc/systemd/system/lxcfs.service.d/container.conf
COPY interfaces /etc/network/interfaces
COPY dnsmasq.conf /etc/dnsmasq.d/vmbr0.conf
COPY ssh-host-keys.service /etc/systemd/system/ssh-host-keys.service
# nftables.service would flush the rules the container runtime keeps for its DNS, so the NAT goes through iptables-nft.
# sshd runs as a service, not from its socket: creating or joining a cluster reloads sshd.service, and the socket would hold port 22.
RUN systemctl mask watchdog-mux.service nftables.service systemd-timesyncd.service getty.target \
        console-getty.service systemd-firstboot.service systemd-networkd-wait-online.service ssh.socket \
    && systemctl enable lxcfs.service dnsmasq.service ssh-host-keys.service ssh.service \
    && test -L /etc/systemd/system/sshd.service \
    && test "$(systemctl is-enabled ssh.socket)" = masked \
    && rm -f /etc/network/interfaces.new

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
