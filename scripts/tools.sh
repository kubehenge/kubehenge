#!/bin/sh
# Installs the tools `make test`, `make dist`, `make image`, the release and the end-to-end tests
# need besides the system's own (curl, jq, openssl, python3), Go, Node and uv among them, at pinned
# versions checked against their published checksums, into a directory of the caller's choosing;
# every one, or only those named:
#
#   scripts/tools.sh <directory> [tool...]
#
# CI puts the directory on PATH. yamllint and zizmor run from scripts/lint's lock file through uv,
# markdownlint from the frontend's through npm.
set -eu

dir=${1:?usage: $0 <directory> [tool...]}
shift
only=" $* "
mkdir -p "${dir}"
dir=$(cd "${dir}" && pwd)
# Go, uv and the other tools installed here come before the system's own for what is built below.
PATH=${dir}:${PATH}
export PATH
here=$(dirname "$0")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
KUBEHENGE_FETCH_STATE=${work}/releases-down
export KUBEHENGE_FETCH_STATE

# wanted <name>: whether the caller named this tool, or named none.
wanted() {
    case "${only}" in
        '  ' | *" $1 "*) true ;;
        *) false ;;
    esac
}

# fetch <url>: downloads to ${work}/download through fetch.sh, which retries what a host resets
# mid-transfer (the caller's checksum makes that safe) and sends every GitHub release asset of the
# run through the API once the release address has failed. KUBEHENGE_FETCH_STATE ties that switch
# to this run.
fetch() {
    "${here}/fetch.sh" "$1" "${work}/download"
}

# tool <name> <url> <sha256> [member of the archive]
tool() {
    # shellcheck disable=SC2310 # wanted only matches a word, nothing in it can fail.
    wanted "$1" || return 0
    # shellcheck disable=SC2310 # its failure is the message below.
    fetch "$2" || {
        echo "tools: could not download $2" >&2
        exit 1
    }
    echo "$3  ${work}/download" | sha256sum -c --quiet -
    case "${4:-}" in
        '') install -m 0755 "${work}/download" "${dir}/$1" ;;
        *.zip) unzip -q -o "${work}/download" -d "${work}/x" && install -m 0755 "${work}/x/${4%.zip}" "${dir}/$1" ;;
        *) tar -xzf "${work}/download" -C "${work}" "$4" && install -m 0755 "${work}/$4" "${dir}/$1" ;;
    esac
    rm -rf "${work}/download" "${work}/x"
}

# release <name> <owner/repository> <tag> <asset> <sha256> [member of the archive]
release() {
    tool "$1" "https://github.com/$2/releases/download/$3/$4" "$5" "${6:-}"
}

# tree <name> <url> <sha256> <directory of its programs in the archive> <program>...: a tool that
# comes as a directory tree, unpacked into <directory>/lib/<name>, with its programs linked beside
# the others.
tree() {
    # shellcheck disable=SC2310
    wanted "$1" || return 0
    # shellcheck disable=SC2310 # its failure is the message below.
    fetch "$2" || {
        echo "tools: could not download $2" >&2
        exit 1
    }
    echo "$3  ${work}/download" | sha256sum -c --quiet -
    rm -rf "${dir:?}/lib/$1" && mkdir -p "${dir}/lib/$1"
    tar -xzf "${work}/download" -C "${dir}/lib/$1" --strip-components=1
    rm -f "${work}/download"
    name=$1 bin=$4
    shift 4
    for program in "$@"; do
        ln -sfn "lib/${name}/${bin}/${program}" "${dir}/${program}"
    done
}

# gobuild <name> <package>: a program built from the module in scripts/<name>, whose go.sum and
# Go's checksum database verify every source file, so Renovate moves it with that module.
gobuild() {
    # shellcheck disable=SC2310 # wanted only matches a word, nothing in it can fail.
    wanted "$1" || return 0
    (cd "${here}/$1" && CGO_ENABLED=0 GOFLAGS='' go build -trimpath -ldflags '-s -w' -o "${dir}/$1" "$2") || {
        echo "tools: could not build $1" >&2
        exit 1
    }
}

# image <name> <reference> <path in the image>: a program copied out of a container image that
# docker pulls by the digest in <reference>, which it checks. A registry that refuses, such as
# with 429, is tried again for a minute.
image() {
    # shellcheck disable=SC2310
    wanted "$1" || return 0
    try=1
    until container=$(docker create --platform linux/amd64 "$2"); do
        if [ "${try}" -eq 4 ]; then
            echo "tools: could not pull $2" >&2
            exit 1
        fi
        sleep "$((try * 10))"
        try=$((try + 1))
    done
    docker cp "${container}:$3" "${dir}/$1" || {
        echo "tools: could not copy $3 out of $2" >&2
        docker rm "${container}" > /dev/null
        exit 1
    }
    docker rm "${container}" > /dev/null
}

# lock <name> <program>: a Python program installed from the lock file in scripts/<name>, with
# every file's hash checked, into <directory>/lib/<name>. It uses the system's Python, which
# stays where the cached directory is restored.
lock() {
    # shellcheck disable=SC2310
    wanted "$2" || return 0
    UV_PROJECT_ENVIRONMENT=${dir}/lib/$1 uv sync --locked --no-dev --no-install-project \
        --python-preference only-system --project "${here}/$1" || {
            echo "tools: could not install $1" >&2
            exit 1
        }
    ln -sfn "lib/$1/bin/$2" "${dir}/$2"
}

# Each tag sits on the line above its SHA-256, so Renovate moves the two together. Go and Node
# publish their checksums beside the download, which Renovate reads from their own lists (the
# custom datasources in renovate.json). Helm and mitmproxy come from a module and a lock file of
# their own, and kubectl from its image by digest.

# Go finds its own tree through the link, and the workflows hold it to this release
# (GOTOOLCHAIN=local) rather than download the one go.mod names.
# renovate: datasource=custom.go-linux-amd64 depName=go
GO=1.27.5
GO_SHA256=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
tree go "https://go.dev/dl/go${GO}.linux-amd64.tar.gz" "${GO_SHA256}" bin go gofmt

# renovate: datasource=custom.node-linux-x64 depName=node
NODE=26.15.1
NODE_SHA256=1866b4e5a0116e006cdffd40c32980429760613406df18fa5e8900efd0a662cd
tree node "https://nodejs.org/dist/v${NODE}/node-v${NODE}-linux-x64.tar.gz" "${NODE_SHA256}" bin node npm npx

# renovate: datasource=github-release-attachments depName=astral-sh/uv
UV=0.14.0
UV_SHA256=5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9
tree uv "https://github.com/astral-sh/uv/releases/download/${UV}/uv-x86_64-unknown-linux-gnu.tar.gz" "${UV_SHA256}" . uv

# renovate: datasource=github-release-attachments depName=opentofu/opentofu
TOFU=v1.13.13
TOFU_SHA256=a3abfbe70027d0fe860b3c47d8fb4cdc7c306a74cc7ffaf1761cd7a99234088f
release tofu opentofu/opentofu "${TOFU}" "tofu_${TOFU#v}_linux_amd64.tar.gz" "${TOFU_SHA256}" tofu

gobuild helm helm.sh/helm/v4/cmd/helm

# renovate: datasource=github-release-attachments depName=terraform-linters/tflint
TFLINT=v0.66.0
TFLINT_SHA256=22be11cadc25cd02401e94c0ccc91aa63467debb8485c2a755d98f4c0a9d1e2e
release tflint terraform-linters/tflint "${TFLINT}" tflint_linux_amd64.zip "${TFLINT_SHA256}" \
    tflint.zip

# renovate: datasource=github-release-attachments depName=golangci/golangci-lint
GOLANGCI_LINT=v2.16.0
GOLANGCI_LINT_SHA256=9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758
release golangci-lint golangci/golangci-lint "${GOLANGCI_LINT}" \
    "golangci-lint-${GOLANGCI_LINT#v}-linux-amd64.tar.gz" "${GOLANGCI_LINT_SHA256}" \
    "golangci-lint-${GOLANGCI_LINT#v}-linux-amd64/golangci-lint"

# renovate: datasource=docker depName=registry.k8s.io/kubectl
KUBECTL=v1.38.0@sha256:7e9c684fa950b451d3e0a1a70f58ed5896873280819abdf83987bddbac65e9c5
image kubectl "registry.k8s.io/kubectl:${KUBECTL}" /bin/kubectl

# The end-to-end tests reach Talos nodes through their API with it.
# renovate: datasource=github-release-attachments depName=siderolabs/talos
TALOSCTL=v1.14.9
TALOSCTL_SHA256=08a909d44f01b9e808734cef4d06c8968b98c4518af2a26f98bcbd21c7e112f8
release talosctl siderolabs/talos "${TALOSCTL}" talosctl-linux-amd64 "${TALOSCTL_SHA256}"

# renovate: datasource=github-release-attachments depName=rhysd/actionlint
ACTIONLINT=v1.7.12
ACTIONLINT_SHA256=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
release actionlint rhysd/actionlint "${ACTIONLINT}" \
    "actionlint_${ACTIONLINT#v}_linux_amd64.tar.gz" "${ACTIONLINT_SHA256}" actionlint

# The distribution's ShellCheck is older, and every release adds optional checks.
# renovate: datasource=github-release-attachments depName=koalaman/shellcheck
SHELLCHECK=v0.12.0
SHELLCHECK_SHA256=11b3672390576d2dc9d7172d52d51a90f917100b07e0f840a1a96bcc6bc9294e
release shellcheck koalaman/shellcheck "${SHELLCHECK}" \
    "shellcheck-${SHELLCHECK}.linux.x86_64.tar.gz" "${SHELLCHECK_SHA256}" "shellcheck-${SHELLCHECK}/shellcheck"

# renovate: datasource=github-release-attachments depName=mvdan/sh
SHFMT=v3.15.0
SHFMT_SHA256=f2492d84c0608cccadabf7b1f94f0b669352f17c5d19ecac5f1418b6835f5e41
release shfmt mvdan/sh "${SHFMT}" "shfmt_${SHFMT}_linux_amd64" "${SHFMT_SHA256}"

# renovate: datasource=github-release-attachments depName=hadolint/hadolint
HADOLINT=v2.17.0
HADOLINT_SHA256=f6b18723466c74b16396a3d9a7018a7822592978a7246ddb6f4e2de1357706b3
release hadolint hadolint/hadolint "${HADOLINT}" hadolint-linux-x86_64 "${HADOLINT_SHA256}"

# renovate: datasource=github-release-attachments depName=crate-ci/typos
TYPOS=v1.53.0
TYPOS_SHA256=e9f7ad767336661a22b4977e929bdb8fef3d3d1ddb630e0cace651058e762681
release typos crate-ci/typos "${TYPOS}" "typos-${TYPOS}-x86_64-unknown-linux-musl.tar.gz" "${TYPOS_SHA256}" ./typos

# `alloy validate` proves that the Alloy configurations the controller generates parse, and that
# their components and arguments exist. It is the release the charts run: TestAlloyToolIsTheChartsRelease holds the two together.
# renovate: datasource=github-release-attachments depName=grafana/alloy
ALLOY=v1.23.0
ALLOY_SHA256=4f29754be839b01d336fc5cc1432a78f8e8c1dc6b827cc92d9f5adfcea5a7863
release alloy grafana/alloy "${ALLOY}" alloy-linux-amd64.zip "${ALLOY_SHA256}" alloy-linux-amd64.zip

# The nightly link check runs it (make links).
# renovate: datasource=github-release-attachments depName=lycheeverse/lychee
LYCHEE=lychee-v0.24.2
LYCHEE_SHA256=1f4e0ef7f6554a6ed33dd7ac144fb2e1bbed98598e7af973042fc5cd43951c9a
release lychee lycheeverse/lychee "${LYCHEE}" lychee-x86_64-unknown-linux-gnu.tar.gz "${LYCHEE_SHA256}" \
    lychee-x86_64-unknown-linux-gnu/lychee

# The release signs its images with it.
# renovate: datasource=github-release-attachments depName=sigstore/cosign
COSIGN=v3.1.7
COSIGN_SHA256=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe
release cosign sigstore/cosign "${COSIGN}" cosign-linux-amd64 "${COSIGN_SHA256}"

# The release writes the SBOMs of its archive and images with it (scripts/sbom.sh).
# renovate: datasource=github-release-attachments depName=anchore/syft
SYFT=v1.58.0
SYFT_SHA256=8bf6b1b9f1cd0b9eaca595f8f4b45f5d2815850a5b0f78d31fac0023772d24e8
release syft anchore/syft "${SYFT}" "syft_${SYFT#v}_linux_amd64.tar.gz" "${SYFT_SHA256}" syft

# The release publishes its MCP Registry entry with it.
# renovate: datasource=github-release-attachments depName=modelcontextprotocol/registry
MCP_PUBLISHER=v1.8.45
MCP_PUBLISHER_SHA256=bc5788bfe84a5766eaed844a17116c12dc4ea1e90d840fa2fa723f7561d05a83
release mcp-publisher modelcontextprotocol/registry "${MCP_PUBLISHER}" mcp-publisher_linux_amd64.tar.gz \
    "${MCP_PUBLISHER_SHA256}" mcp-publisher

# The end-to-end lanes behind TLS inspection and a proxy run it (test/e2e/ci/egress.sh).
lock mitmproxy mitmdump
