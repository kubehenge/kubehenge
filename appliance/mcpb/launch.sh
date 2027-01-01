#!/bin/sh
set -eu
exe="${0%/*}/kubehenge-$(uname -s)-$(uname -m)"
[ -x "${exe}" ] || chmod +x "${exe}"
exec "${exe}" "$@"
