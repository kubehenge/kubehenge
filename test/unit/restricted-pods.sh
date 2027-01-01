#!/bin/sh
set -eu

here=$(dirname "$0")
root=$(mktemp -d)
trap 'rm -rf "${root}"' EXIT
mkdir "${root}/bin"
# shellcheck source=../e2e/common.sh
. "${here}/../e2e/common.sh"

passes=0 failures=0
expect() {
    if [ "$3" = "$2" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s\n  wanted: %s\n  got:    %s\n' "$1" "$2" "$3"
        failures=$((failures + 1))
    fi
}

cat > "${root}/bin/kubectl" << EOF
#!/bin/sh
case "\$*" in
    *"get namespaces"*) cat "${root}/labelled" ;;
    *"label --dry-run=server"*)
        cat "${root}/warnings" >&2
        echo 'namespace/x labelled (server dry run)'
        ;;
esac
EOF
chmod +x "${root}/bin/kubectl"
PATH="${root}/bin:${PATH}"

cat > "${root}/warnings" << 'EOF'
Warning: existing pods in namespace "capi-operator-system" violate the new PodSecurity enforce level "restricted:latest"
Warning: capi-operator-controller-manager-abc (and 1 other pod): allowPrivilegeEscalation != false, unrestricted capabilities, runAsNonRoot != true, seccompProfile
Warning: existing pods in namespace "kube-system" violate the new PodSecurity enforce level "restricted:latest"
Warning: kube-proxy-x: privileged
Warning: existing pods in namespace "node-exporter" violate the new PodSecurity enforce level "restricted:latest"
Warning: node-exporter-y: host namespaces
EOF
echo node-exporter > "${root}/labelled"

check() {
    # shellcheck disable=SC2310 # its failure is the answer.
    if out=$( (check_restricted_pods "$@") 2>&1); then out=ok; fi
}
check kc kube-system
expect "a namespace falling short is named with its pod, the labelled and listed ones are not" \
    "FAIL: pods short of Pod Security's restricted level (a namespace is labelled below it only where a pod needs more):
namespace capi-operator-system
  pod capi-operator-controller-manager-abc (and 1 other pod): allowPrivilegeEscalation != false, unrestricted capabilities, runAsNonRoot != true, seccompProfile" "${out}"

check kc kube-system capi-operator-system
expect "every namespace listed or labelled passes" ok "${out}"

: > "${root}/warnings"
check kc
expect "no warning passes" ok "${out}"

printf 'restricted-pods: %d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]
