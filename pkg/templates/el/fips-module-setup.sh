#!/bin/bash

check() {
    return 255
}

depends() {
    echo fips ostree
}

install() {
    # shellcheck disable=SC2154 # dracut sets moddir for a module's install.
    inst_hook pre-pivot 00 "${moddir}/kubehenge-fips-boot.sh"
    inst_hook pre-pivot 02 "${moddir}/kubehenge-fips-unboot.sh"
}
