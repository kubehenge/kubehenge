#!/bin/sh
# Starts the command line built for this system. An MCP bundle chooses by system, not by processor.
set -eu
exe="${0%/*}/kubehenge-$(uname -s)-$(uname -m)"
# A client that unpacks a bundle may drop the mode that lets a file run.
[ -x "${exe}" ] || chmod +x "${exe}"
exec "${exe}" "$@"
