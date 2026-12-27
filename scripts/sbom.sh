#!/bin/sh
# Writes the SPDX SBOM of release archives or an image with syft (scripts/syft.yaml), then checks it
# lists what ships, since an SBOM that lists nothing looks exactly like a passing step:
#
#   scripts/sbom.sh archive <archive> <version> <sbom>
#   scripts/sbom.sh client <version> <sbom> <archive>...
#   scripts/sbom.sh image <repository@digest> <main module> <sbom>
#
# An archive's SBOM has to list every file in it with its SHA-256, every module each of its Go
# binaries records, the interface's packages at the versions its lock file holds, and the OpenTofu
# providers at the versions the module's lock file holds. The command line's archives and MCP bundle
# share one SBOM, held to the same but for the providers. An image's has to list the Go module its program is built
# from and the base image's Debian packages.
set -eu

usage() {
    echo "usage: $0 archive <archive> <version> <sbom>" >&2
    echo "       $0 client <version> <sbom> <archive>..." >&2
    echo "       $0 image <repository@digest> <main module> <sbom>" >&2
    exit 2
}
[ $# -ge 4 ] || usage
[ "$1" = client ] || [ $# -eq 4 ] || usage
scripts=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

fail() {
    echo "sbom: $*" >&2
    failed=1
}

# need <name> [version]: fails the check unless the SBOM lists the package, at that version if one
# is given.
need() {
    jq -e --arg n "$1" --arg v "${2-}" \
        'any(.packages[]; .name == $n and ($v == "" or .versionInfo == $v))' "${sbom}" > /dev/null ||
        fail "${sbom} does not list $1${2:+ $2}"
}

# unpack <archive> [directory]: unpacks it under in/, and adds its files to members as the SBOM of
# in/ names them.
unpack() {
    mkdir -p "${work}/in/${2-}"
    case $1 in
        *.zip | *.mcpb)
            unzip -q "$1" -d "${work}/in/${2-}"
            unzip -Z1 "$1" > "${work}/list"
            ;;
        *)
            tar -xzf "$1" -C "${work}/in/${2-}"
            tar -tzf "$1" > "${work}/list"
            ;;
    esac
    sed -e 's|^\./||' -e '/\/$/d' -e '/^$/d' -e "s|^|${2:+$2/}|" "${work}/list" >> "${work}/members"
}

# describe <version> <sbom> <binaries>: writes the SBOM of what unpack laid under in/, and checks it.
describe() {
    version=$1 sbom=$2
    # The frontend's packages are bundled into the binary, which names none of them; the lock
    # file they were installed from does, and it is the one file syft reads that is not shipped.
    cp "${scripts}/../web/package-lock.json" "${work}/in/package-lock.json"
    syft scan "dir:${work}/in" --config "${scripts}/syft.yaml" --quiet \
        --source-name kubehenge --source-version "${version}" --output "spdx-json=${sbom}"

    need kubehenge "${version}"

    LC_ALL=C sort -o "${work}/members" "${work}/members"
    jq -r '(.files // [])[] | select(any((.checksums // [])[]; .algorithm == "SHA256")) | .fileName' "${sbom}" |
        sed '/^package-lock\.json$/d' | LC_ALL=C sort > "${work}/listed"
    diff -u "${work}/members" "${work}/listed" || fail "the files ${sbom} lists with a SHA-256 are not the archives'"

    # What each Go binary records: its main module, and every module it was built from, as the
    # replacement where go.mod replaces one. The main module's version is the build's own
    # account of its commit, which syft may spell otherwise, so only its name has to match.
    go version -m "${work}/in" > "${work}/buildinfo"
    found=$(awk -F '\t' '$2 == "mod" && $3 == "github.com/kubehenge/kubehenge" { n++ } END { print n + 0 }' "${work}/buildinfo")
    [ "${found}" -eq "$3" ] || fail "go version -m finds ${found} kubehenge binaries, not $3"
    awk -F '\t' '
        function flush() { if (name != "") print kind, name, version; name = "" }
        $2 == "mod" || $2 == "dep" { flush(); kind = $2; name = $3; version = $4 }
        $2 == "=>" { name = $3; version = $4 }
        END { flush() }' "${work}/buildinfo" | LC_ALL=C sort -u > "${work}/modules"
    while read -r kind name module; do
        case ${kind} in
            mod) need "${name}" ;;
            *) need "${name}" "${module}" ;;
        esac
    done < "${work}/modules"

    jq -r --slurpfile lock "${scripts}/../web/package-lock.json" \
        '.dependencies | keys[] | "\(.) \($lock[0].packages["node_modules/" + .].version)"' \
        "${scripts}/../web/package.json" > "${work}/packages"
    [ -s "${work}/packages" ] || fail "web/package.json names no dependencies"
    while read -r name module; do
        need "${name}" "${module}"
    done < "${work}/packages"
}

case $1 in
    archive)
        unpack "$2"
        describe "$3" "$4" 1

        awk '/^provider "/ { gsub(/"/, "", $2); name = $2 }
            /^ *version *=/ && name != "" { gsub(/"/, "", $3); print name, $3; name = "" }' \
            "${work}/in/share/kubehenge/management-cluster/.terraform.lock.hcl" > "${work}/providers"
        [ -s "${work}/providers" ] || fail "the management-cluster module's lock file names no providers"
        while read -r name module; do
            need "${name}" "${module}"
        done < "${work}/providers"
        ;;
    client)
        version=$2 out=$3
        shift 3
        binaries=$#
        for archive; do
            name=${archive##*/}
            name=${name%.zip}
            unpack "${archive}" "${name%.tar.gz}"
            case ${archive} in
                # One per system in the MCP bundle, where each other archive holds one.
                *.mcpb) binaries=$((binaries - 1 + $(grep -c '^server/kubehenge' "${work}/list"))) ;;
                *) ;;
            esac
        done
        describe "${version}" "${out}" "${binaries}"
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
