#!/bin/sh
# dracut's fips module reads the kernel checksum from /boot, where ostree does not put it.
# shellcheck disable=SC2154 # dracut sets NEWROOT for every pre-pivot hook.
# shellcheck source=/dev/null # dracut's own library, only in the initramfs
command -v ismounted > /dev/null || . /lib/dracut-lib.sh

fips=$(cat /proc/sys/crypto/fips_enabled 2> /dev/null) || fips=
if [ "${fips}" = 1 ] && [ -d "${NEWROOT}/sysroot/boot/ostree" ] && ! ismounted "${NEWROOT}/boot"; then
    mount --bind -o ro "${NEWROOT}/sysroot/boot" "${NEWROOT}/boot" && : > /tmp/kubehenge-fips-boot
fi
