#!/bin/sh
# shellcheck disable=SC2154 # dracut sets NEWROOT for every pre-pivot hook.
if [ -f /tmp/kubehenge-fips-boot ]; then
    umount "${NEWROOT}/boot"
    rm -f /tmp/kubehenge-fips-boot
fi
