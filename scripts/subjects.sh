#!/bin/sh
set -eu

kind=${1:?usage: $0 title | commits}
case ${kind} in
    title) max=64 ;;
    commits) max=72 ;;
    *)
        printf 'subjects: unknown kind %s, title or commits\n' "${kind}" >&2
        exit 2
        ;;
esac

LC_ALL=C awk -v kind="${kind}" -v max="${max}" '
    {
        read = $0
        gsub(/[\200-\277]/, "", read)
    }
    length(read) <= max + 0 { next }
    kind == "commits" && /^Merge (remote-tracking )?branch '\''[^'\'']+'\''( of [^ ]+)?( into [^ ]+)?$/ { next }
    {
        printf "subjects: the %s is %d characters, %d at most: %s\n", kind == "title" ? "title" : "commit subject", length(read), max, $0 > "/dev/stderr"
        bad = 1
    }
    END { exit bad }
'
