# shellcheck shell=sh
bundle_init() {
    work=$(readlink -f "$1")
    dir=${work}/bundle
    bundle=$(dirname "$(readlink -f "$0")")
    repo=$(readlink -f "${bundle}/../../..")
    out=${dir}/proofs.txt
    umask 022
    mkdir -p "${dir}/bin"
}

proof() {
    proof_evidence=$(printf '%s' "$4" | tr '\n\r\t' '   ' | cut -c1-900)
    printf 'PROOF %s %s: %s %s\n' "$1" "$2" "$3" "${proof_evidence}" | tee -a "${out}"
}

could_not_run() {
    echo "the proof could not run: $*" >&2
    exit 3
}

pve() { docker exec kubehenge-e2e-pve "$@"; }

pinned() {
    "${repo}/scripts/fetch.sh" "$1" "$3" || could_not_run "downloading $1"
    echo "$2  $3" | sha256sum -c --quiet - || could_not_run "$1 does not have its pinned SHA-256"
}

refuser() {
    : > "$4"
    python3 "${bundle}/refuse.py" "$1" "$2" "$3" >> "$4" 2>&1 &
    echo "$!" >> "${dir}/pids"
    answers "$1" "$2"
}

asked() {
    sed -n 's/^REQUEST //p' "$1" | grep -v ' /$' | sort -u | tr '\n' ';'
}

fileserver() {
    python3 -m http.server "$2" --bind "$1" --directory "$3" > "$4" 2>&1 &
    echo "$!" >> "${dir}/pids"
    answers "$1" "$2"
}

answers() {
    answers_tries=0
    until curl -s -o /dev/null --max-time 2 "http://$1:$2/"; do
        answers_tries=$((answers_tries + 1))
        [ "${answers_tries}" -lt 30 ] || could_not_run "nothing answers on $1:$2"
        sleep 1
    done
}

stop_servers() {
    [ -f "${dir}/pids" ] || return 0
    while read -r stop_pid; do
        kill "${stop_pid}" 2> /dev/null || true
    done < "${dir}/pids"
    rm -f "${dir}/pids"
}
