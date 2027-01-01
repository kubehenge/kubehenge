#!/bin/sh
set -eu

dir=${1:?usage: $0 <directory>}

# ko gzips layers with the Go that compiled it, so a new ko or Go pin changes the image digests
# that management-cluster/versions.tf names.
# renovate: datasource=github-releases depName=ko-build/ko
KO=v0.19.2
# renovate: datasource=golang-version depName=go
KO_GO=1.27.5

ko=${dir}/ko$(go env GOEXE)
if [ -x "${ko}" ] && go version -m "${ko}" 2> /dev/null | grep -q ": go${KO_GO}$" &&
    go version -m "${ko}" | grep -Eq "^[[:space:]]+mod[[:space:]]+github.com/google/ko[[:space:]]+${KO}[[:space:]]"; then
    exit 0
fi
CGO_ENABLED=0 GOTOOLCHAIN=go${KO_GO} GOFLAGS='' GOBIN=${dir} go install "github.com/google/ko@${KO}" || {
    echo "ko: could not build ko ${KO} with Go ${KO_GO}" >&2
    exit 1
}
