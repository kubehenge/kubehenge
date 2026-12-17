#!/bin/sh
set -eu

usage() {
    echo "usage: $0 archive <archive> <version> <sbom>" >&2
    echo "       $0 image <repository@digest> <main module> <sbom>" >&2
    exit 2
}
[ $# -eq 4 ] || usage
scripts=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

fail() {
    echo "sbom: $*" >&2
    failed=1
}

need() {
    jq -e --arg n "$1" --arg v "${2-}" \
        'any(.packages[]; .name == $n and ($v == "" or .versionInfo == $v))' "${sbom}" > /dev/null ||
        fail "${sbom} does not list $1${2:+ $2}"
}

case $1 in
    archive)
        archive=$2 version=$3 sbom=$4
        mkdir "${work}/in"
        tar -xzf "${archive}" -C "${work}/in"
        cp "${scripts}/../web/package-lock.json" "${work}/in/package-lock.json"
        syft scan "dir:${work}/in" --config "${scripts}/syft.yaml" --quiet \
            --source-name kubehenge --source-version "${version}" --output "spdx-json=${sbom}"

        need kubehenge "${version}"

        tar -tzf "${archive}" | sed -e 's|^\./||' -e '/\/$/d' -e '/^$/d' | LC_ALL=C sort > "${work}/members"
        jq -r '(.files // [])[] | select(any((.checksums // [])[]; .algorithm == "SHA256")) | .fileName' "${sbom}" |
            sed '/^package-lock\.json$/d' | LC_ALL=C sort > "${work}/listed"
        diff -u "${work}/members" "${work}/listed" || fail "the files ${sbom} lists with a SHA-256 are not the archive's"

        go version -m "${work}/in" | awk -F '\t' '
            function flush() { if (name != "") print kind, name, version; name = "" }
            $2 == "mod" || $2 == "dep" { flush(); kind = $2; name = $3; version = $4 }
            $2 == "=>" { name = $3; version = $4 }
            END { flush() }' > "${work}/modules"
        grep -q '^mod github.com/kubehenge/kubehenge ' "${work}/modules" ||
            fail "go version -m finds no kubehenge binary in ${archive}"
        while read -r kind name version; do
            case ${kind} in
                mod) need "${name}" ;;
                *) need "${name}" "${version}" ;;
            esac
        done < "${work}/modules"

        jq -r --slurpfile lock "${scripts}/../web/package-lock.json" \
            '.dependencies | keys[] | "\(.) \($lock[0].packages["node_modules/" + .].version)"' \
            "${scripts}/../web/package.json" > "${work}/packages"
        [ -s "${work}/packages" ] || fail "web/package.json names no dependencies"
        while read -r name version; do
            need "${name}" "${version}"
        done < "${work}/packages"

        awk '/^provider "/ { gsub(/"/, "", $2); name = $2 }
            /^ *version *=/ && name != "" { gsub(/"/, "", $3); print name, $3; name = "" }' \
            "${work}/in/share/kubehenge/management-cluster/.terraform.lock.hcl" > "${work}/providers"
        [ -s "${work}/providers" ] || fail "the management-cluster module's lock file names no providers"
        while read -r name version; do
            need "${name}" "${version}"
        done < "${work}/providers"
        ;;
    image)
        ref=$2 main=$3 sbom=$4
        case ${ref} in
            *@sha256:*) ;;
            *) usage ;;
        esac
        syft scan "registry:${ref}" --config "${scripts}/syft.yaml" --quiet \
            --source-name "${ref%@*}" --source-version "${ref#*@}" --output "spdx-json=${sbom}"
        need "${main}"
        jq -e 'any(.packages[]; any((.externalRefs // [])[];
                .referenceType == "purl" and (.referenceLocator | startswith("pkg:deb/"))))' \
            "${sbom}" > /dev/null || fail "${sbom} lists none of the base image's packages"
        ;;
    *) usage ;;
esac

exit "${failed}"
