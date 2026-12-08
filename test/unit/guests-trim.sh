#!/bin/sh
# Unit test of how test/e2e/ci/guests.sh has the guests drop their page cache while memory is short:
# stand-ins for docker (Proxmox VE's qm), pgrep, date and sleep, two VMs of which one runs no
# commands, and the machine's memory. A stand-in clock moves 15 s each time record sleeps. Needs no
# Proxmox VE.
#
#   test/unit/guests-trim.sh
set -eu

here=$(dirname "$0")
guests=${here}/../e2e/ci/guests.sh
root=$(mktemp -d)
bin=${root}/bin
mkdir "${bin}" "${root}/proc" "${root}/proc/7101" "${root}/proc/7102"
trap 'rm -rf "${root}"' EXIT

passes=0 failures=0
# same <what> <wanted> <got>
same() {
    if [ "$2" = "$3" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s\n  wanted: %s\n  got:    %s\n' "$1" "$2" "$3"
        failures=$((failures + 1))
    fi
}

printf -- '-id\000101\000-name\000cp\000' > "${root}/proc/7101/cmdline"
printf -- '-id\000102\000-name\000talos\000' > "${root}/proc/7102/cmdline"
# VM 101's counters. VM 102 has none, so a sample leaves it out.
mkdir "${root}/proc/7101/net"
echo '7101 (kvm) S 0 0 0 0 0 0 0 0 0 0 300 200 0' > "${root}/proc/7101/stat"
printf 'VmRSS:\t2048 kB\nVmSwap:\t0 kB\n' > "${root}/proc/7101/status"
printf 'Inter-|\n face |\ntap101i0: 0 0 0 0 0 0 0 0 4096 0 0 0 0 0 0 0\n' > "${root}/proc/7101/net/dev"
echo 'read_bytes: 8192' > "${root}/proc/7101/io"
memory() { printf 'MemTotal: 16000000 kB\nMemAvailable: %s kB\n' "$(($1 * 1024))" > "${root}/proc/meminfo"; }

# Each ask goes to asked; VM 102 refuses, as Talos's agent runs no commands.
cat > "${bin}/docker" << EOF
#!/bin/sh
echo "\$*" >> "${root}/asked"
case "\$*" in *" exec 102 "*) exit 1 ;; esac
EOF
cat > "${bin}/pgrep" << 'EOF'
#!/bin/sh
printf '7101\n7102\n'
EOF
# The stand-ins read their files with read, as every process they start costs time on Windows.
cat > "${bin}/date" << EOF
#!/bin/sh
read -r now < "${root}/now"
case "\$*" in
    *+%s*) echo "\${now}" ;;
    *) printf '00:%02d:%02d\n' \$(((now / 60) % 60)) \$((now % 60)) ;;
esac
EOF
# Fails the tenth round, which ends record, as it runs under set -e.
cat > "${bin}/sleep" << EOF
#!/bin/sh
read -r now < "${root}/now"
echo \$((now + 15)) > "${root}/now"
rounds=0
[ ! -f "${root}/rounds" ] || read -r rounds < "${root}/rounds"
rounds=\$((rounds + 1))
echo "\${rounds}" > "${root}/rounds"
[ "\${rounds}" -lt 10 ]
EOF
chmod +x "${bin}"/*

# run <MiB available> <command> [<environment>...]: guests.sh <command> on a fresh record, from 60
# seconds past the hour.
run() {
    memory "$1"
    echo 60 > "${root}/now"
    rm -f "${root}/asked" "${root}/rounds" "${root}/guests.txt" "${root}/guests.txt.trims"
    command=$2
    shift 2
    env PATH="${bin}:${PATH}" KUBEHENGE_E2E_GUESTS_PROC="${root}/proc" KUBEHENGE_E2E_BALLOON_FILE="${root}/no-balloons" "$@" \
        sh "${guests}" "${command}" "${root}/guests.txt" > /dev/null 2>&1 || true
}
# Sets asks to the number of asks, first_ask to the first and trims to what was noted.
read_back() {
    asks=0 first_ask='' trims=''
    if [ -f "${root}/asked" ]; then
        while IFS= read -r line; do
            [ "${asks}" -gt 0 ] || first_ask=${line}
            asks=$((asks + 1))
        done < "${root}/asked"
    fi
    if [ -f "${root}/guests.txt.trims" ]; then
        while IFS= read -r line; do
            trims=${trims:+${trims}
}${line}
        done < "${root}/guests.txt.trims"
    fi
}

run 1500 trim
read_back
same "short of memory, each running guest is asked once" 2 "${asks}"
same "the ask drops the page cache through the guest agent" \
    "exec kubehenge-e2e-pve qm guest exec 101 --timeout 20 -- sh -c echo 1 > /proc/sys/vm/drop_caches" \
    "${first_ask}"
same "only the guest that dropped it is noted, with the MiB available" "00:01:00 101 1500" "${trims}"

run 4096 trim
read_back
same "with memory to spare, no guest is asked" 0 "${asks}"

printf 'cp 1536\n' > "${root}/balloons"
run 3000 trim KUBEHENGE_E2E_BALLOON_FILE="${root}/balloons"
read_back
same "guests with balloons are asked from 4 GiB" 2 "${asks}"
run 3000 trim
read_back
same "guests without balloons are not asked at 3 GiB" 0 "${asks}"

run 1500 trim KUBEHENGE_E2E_TRIM_BELOW=0
read_back
same "0 turns it off" 0 "${asks}"

# Ten rounds, 15 s apart: from 60 s to 195 s. Each guest is asked at 60 and again at 180.
run 1500 record
read_back
same "record asks each guest again only after 2 minutes" 4 "${asks}"
same "record notes each time the guest dropped it" "00:01:00 101 1500
00:03:00 101 1500" "${trims}"
read -r first_sample < "${root}/guests.txt"
same "record samples each VM from the same processes it lists" "00:01:00 7101 101 cp 500 2048 0 4096 8192 - - -" \
    "${first_sample}"
sh "${guests}" summary "${root}/guests.txt" > "${root}/summary" 2>&1 || true
line='' dropped=false
while IFS= read -r summary_line; do
    case ${summary_line} in
        'guests that dropped'*) dropped=true ;;
        *) ;;
    esac
    case ${dropped}:${summary_line} in
        true:'  101:'*) line=${summary_line} ;;
        *) ;;
    esac
done < "${root}/summary"
same "the summary names the guest that dropped its cache" \
    "  101: 2 times, first at 00:01:00 (1500), last at 00:03:00 (1500)" "${line}"

echo "guests-trim: ${passes} passed, ${failures} failed"
[ "${failures}" -eq 0 ]
