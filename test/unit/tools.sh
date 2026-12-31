#!/bin/sh
# Unit test of scripts/tools.sh's copy out of a container image, with stand-ins for docker and
# sleep: a refused pull is tried again, and a failure leaves no container behind.
#
#   test/unit/tools.sh
set -eu

tools=$(cd "$(dirname "$0")/../../scripts" && pwd)/tools.sh
root=$(mktemp -d)
trap 'rm -rf "${root}"' EXIT

mkdir "${root}/bin"
cat > "${root}/bin/docker" << 'EOF'
#!/bin/sh
printf '%s\n' "$1" >> "${STUB_LOG}"
case "$1" in
    create)
        creates=$(grep -c '^create$' "${STUB_LOG}")
        [ "${creates}" -gt "${STUB_REFUSALS:-0}" ] || exit 1
        echo container
        ;;
    cp) exit "${STUB_CP:-0}" ;;
    *) ;;
esac
EOF
printf '#!/bin/sh\n' > "${root}/bin/sleep"
chmod +x "${root}/bin/docker" "${root}/bin/sleep"

failures=0
# run <what> <exit code> <docker calls> [variable=value...]
run() {
    what=$1 wanted="$2 $3"
    shift 3
    : > "${root}/log"
    status=0
    env "$@" PATH="${root}/bin:${PATH}" STUB_LOG="${root}/log" \
        sh "${tools}" "${root}/dir" kubectl > "${root}/out" 2>&1 || status=$?
    calls=$(tr '\n' ' ' < "${root}/log")
    got="${status} ${calls% }"
    if [ "${got}" != "${wanted}" ]; then
        printf 'FAIL: %s\n  wanted: %s\n  got:    %s\n' "${what}" "${wanted}" "${got}"
        cat "${root}/out"
        failures=$((failures + 1))
    fi
}

run 'two refusals, then the image' 0 'create create create cp rm' STUB_REFUSALS=2
run 'a registry that keeps refusing' 1 'create create create create' STUB_REFUSALS=9
run 'a failed copy removes the container' 1 'create cp rm' STUB_CP=1

[ "${failures}" -eq 0 ] || exit 1
echo 'tools: ok'
