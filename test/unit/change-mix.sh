#!/bin/sh
# Unit test of test/e2e/ci/change-mix-draw.sh, which draws the change-mix lane's distribution and
# changes: the draw is stable for a seed, differs across seeds, takes three distinct changes that
# apply to the distribution, and over 60 seeds every change meets every distribution it applies to.
#
#   test/unit/change-mix.sh
set -eu

here=$(dirname "$0")
# shellcheck source=../e2e/ci/change-mix-draw.sh
. "${here}/../e2e/ci/change-mix-draw.sh"

passes=0 failures=0
ok() { passes=$((passes + 1)); }
bad() {
    printf 'FAIL: %s\n' "$*"
    failures=$((failures + 1))
}

draws=' '
met=' '
seed=0
while [ "${seed}" -lt 60 ]; do
    change_mix_draw "${seed}"
    first=${mix_distribution}:${mix_changes}
    change_mix_draw "${seed}"
    if [ "${mix_distribution}:${mix_changes}" = "${first}" ]; then ok; else bad "seed ${seed} draws ${first} and then ${mix_distribution}:${mix_changes}"; fi
    # shellcheck disable=SC2086 # one change per word
    set -- ${mix_changes}
    if [ $# -eq 3 ]; then ok; else bad "seed ${seed} draws ${#} changes: ${mix_changes}"; fi
    if [ "$1" != "$2" ] && [ "$1" != "$3" ] && [ "$2" != "$3" ]; then ok; else bad "seed ${seed} repeats a change: ${mix_changes}"; fi
    for change in "$@"; do
        # shellcheck disable=SC2310 # its status is the answer.
        if change_mix_applies "${change}" "${mix_distribution}"; then ok; else bad "seed ${seed} draws ${change} for ${mix_distribution}, which it does not apply to"; fi
        case " ${change_mix_all} " in
            *" ${change} "*) ok ;;
            *) bad "seed ${seed} draws ${change}, which is not in the catalogue" ;;
        esac
        met="${met}${mix_distribution}:${change} "
    done
    draws="${draws}${first} "
    seed=$((seed + 1))
done

# Seeds differ: not one draw for all of them, and the distribution moves on every seed.
change_mix_draw 0
zero=${mix_distribution}:${mix_changes}
distinct=0
for seed in 1 2 3 4 5 6 7 8; do
    change_mix_draw "${seed}"
    [ "${mix_distribution}:${mix_changes}" = "${zero}" ] || distinct=$((distinct + 1))
done
if [ "${distinct}" -eq 8 ]; then ok; else bad "only ${distinct} of 8 seeds draw something other than seed 0"; fi
change_mix_draw 0
first_distribution=${mix_distribution}
change_mix_draw 1
if [ "${mix_distribution}" != "${first_distribution}" ]; then ok; else bad "seeds 0 and 1 draw the same distribution"; fi

# Every change meets every distribution it applies to within the 60 seeds.
for distribution in kubeadm rke2 k3s talos; do
    for change in ${change_mix_all}; do
        # shellcheck disable=SC2310 # its status is the answer.
        change_mix_applies "${change}" "${distribution}" || continue
        case "${met}" in
            *" ${distribution}:${change} "*) ok ;;
            *) bad "no seed of 60 draws ${change} for ${distribution}" ;;
        esac
    done
done

# Every change has a time limit, and a change that is no change has none.
for change in ${change_mix_all}; do
    # shellcheck disable=SC2310 # its status is the answer.
    limit=$(change_mix_timeout "${change}")
    if [ -n "${limit}" ]; then ok; else bad "${change} has no timeout"; fi
done
# shellcheck disable=SC2310 # its status is the answer.
if change_mix_timeout nonsense > /dev/null 2>&1; then bad "an unknown change has a timeout"; else ok; fi

# The seed is a whole number, and KUBEHENGE_E2E_CHANGE_SEED sets it.
KUBEHENGE_E2E_CHANGE_SEED=42 change_mix_seed
if [ "${mix_seed}" = 42 ]; then ok; else bad "the seed set is ${mix_seed}, not 42"; fi
# shellcheck disable=SC2310 # its status is the answer.
if KUBEHENGE_E2E_CHANGE_SEED=x1 change_mix_seed 2> /dev/null; then bad "a seed of letters was taken"; else ok; fi
unset KUBEHENGE_E2E_CHANGE_SEED
change_mix_seed
case ${mix_seed} in
    '' | *[!0-9]*) bad "the default seed is ${mix_seed}" ;;
    *) ok ;;
esac

printf 'change-mix: %d passed, %d failed\n' "${passes}" "${failures}"
[ "${failures}" -eq 0 ]
