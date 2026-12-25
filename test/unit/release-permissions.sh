#!/bin/sh
# Unit test of the release workflow's permissions: release.yml grants every one that a job of
# release-build.yml asks for, as GitHub refuses to start the run otherwise.
#
#   test/unit/release-permissions.sh
set -eu

workflows=$(cd "$(dirname "$0")/../../.github/workflows" && pwd)

# permissions <file> [job]: the "<scope> <level>" lines of the file's jobs, or of one job.
permissions() {
    awk -v only="${2:-}" '
        /^  [a-z-]+:/ { job = $1; sub(":", "", job); inside = 0 }
        /^    [a-z-]+:/ { inside = $1 == "permissions:" && (only == "" || job == only) }
        inside && /^      [a-z-]+: / { sub(":", "", $1); print $1, $2 }
    ' "${workflows}/$1" | sort -u
}

granted=$(permissions release.yml build)
asked=$(permissions release-build.yml)
[ -n "${asked}" ] || {
    echo "FAIL: found no permissions in release-build.yml"
    exit 1
}

missing=$(echo "${asked}" | while read -r scope level; do
    echo "${granted}" | grep -Eqx "${scope} (${level}|write)" || echo "${scope}: ${level}"
done)
if [ -n "${missing}" ]; then
    echo "FAIL: release.yml does not grant what release-build.yml asks for:"
    echo "${missing}"
    exit 1
fi
echo "release permissions: ok"
