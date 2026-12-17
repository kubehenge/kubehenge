#!/bin/sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
script=${here}/../../scripts/changelog.sh
root=$(mktemp -d)
trap 'rm -rf "${root}"' EXIT

passes=0 failures=0
same() {
    if [ "$2" = "$3" ]; then
        passes=$((passes + 1))
    else
        printf 'FAIL: %s\n  wanted: %s\n  got:    %s\n' "$1" "$2" "$3"
        failures=$((failures + 1))
    fi
}
mentions() {
    case $3 in
        *"$2"*) passes=$((passes + 1)) ;;
        *)
            printf 'FAIL: %s\n  wanted: %s\n  got:    %s\n' "$1" "$2" "$3"
            failures=$((failures + 1))
            ;;
    esac
}

released='## [0.4.2] - 2026-11-05

### Highlights

- Old highlight.

### Fixed

- Old line.'

changelog_of() {
    text=$(cat "${root}/$1/docs/changelog.md")
}
section_of() {
    text=$(sed -n "/^## \\[$2\\]/,/^## \\[$3\\]/p" "${root}/$1/docs/changelog.md")
}
files_in() {
    count=0
    for f in "${root}/$1/docs/changes"/*; do
        [ -e "${f}" ] || continue
        count=$((count + 1))
    done
}

repo() {
    dir=${root}/$1
    mkdir -p "${dir}/scripts" "${dir}/docs/changes"
    cp "${script}" "${dir}/scripts/changelog.sh"
    printf '# Changelog\n\n## [Unreleased]\n\n%s\n' "${2:-${released}}" > "${dir}/docs/changelog.md"
    git -C "${dir}" init -q
    git -C "${dir}" config user.name test
    git -C "${dir}" config user.email test@example.invalid
    git -C "${dir}" config commit.gpgsign false
    git -C "${dir}" config core.hooksPath /dev/null
    git -C "${dir}" add .
    git -C "${dir}" commit -q -m base
}
fragment() {
    printf '%s\n' "$3" > "${root}/$1/docs/changes/$2.md"
    git -C "${root}/$1" add docs/changes
    git -C "${root}/$1" commit -q -m "$2"
}
page() {
    printf '%s\n' "$3" > "${root}/$1/docs/$2.md"
    git -C "${root}/$1" add docs
    git -C "${root}/$1" commit -q -m "$2"
}
run() {
    name=$1
    shift
    status=0
    out=$(cd "${root}/${name}" && sh scripts/changelog.sh "$@" 2>&1) || status=$?
}
refused() {
    repo "$1"
    fragment "$1" bad "$2"
    run "$1" check
    same "$1: refused" 1 "${status}"
    mentions "$1: says why" "docs/changes/bad.md" "${out}"
    mentions "$1: says why" "$3" "${out}"
}
section_refused() {
    repo "$1" "$2"
    run "$1" check
    same "$1: refused" 1 "${status}"
    mentions "$1: says why" "$3" "${out}"
}

long=$(printf '%0201d' 0 | tr 0 a)
accented=$(printf '%0199d' 0 | sed 's/0/é/g')
anchor=$(printf '%0150d' 0 | tr 0 a)

repo valid
page valid install "## ${anchor}"
fragment valid good "### Before you upgrade

- Upgrade the appliance before its clusters. Each cluster's page says when it may follow.

### Added

- A \`--vlan\` option for the container's network, described in [install.md](install.md#${anchor}).
- ${accented}.

### Changed

- Workers get 6144 MiB, up from 4096 MiB, so 1.0.0 stays one word.

### Fixed

- Nodes keep their identity.

### Removed

- The \`--old\` option.

### Security

- The API token is never logged.

### Internal

- CI runs the shell tests."
run valid check
same 'valid fragment: passes' 0 "${status}"
same 'valid fragment: says nothing' '' "${out}"

refused unknown-heading '### Misc

- A line.' 'an unknown heading'
refused wrong-level '## Added

- A line.' 'an unknown heading'
refused missing-heading '- A line without a heading.' 'a bullet before any heading'
refused too-long "### Fixed

- ${long}." 'a bullet over 200 characters (202)'
refused three-sentences '### Fixed

- Nodes keep their identity. A reboot keeps it too. So does a move.' 'a bullet of more than two sentences'
refused no-full-stop '### Fixed

- Nodes keep their identity' 'does not end in a full stop'
refused prose '### Fixed

A line without a bullet.' 'not a heading, a bullet or a blank line'
refused nested '### Fixed

- A line.
  - A line under it.' 'not a heading, a bullet or a blank line'
refused no-bullet '### Fixed' 'no bullet'
refused empty '' 'no bullet'

section_refused out-of-order '## [0.4.2] - 2026-11-05

### Highlights

- A highlight.

### Fixed

- A fix.

### Added

- A feature.' 'a heading out of order'
section_refused highlights-not-first '## [0.4.2] - 2026-11-05

### Added

- A feature.

### Highlights

- A highlight.' 'a heading out of order'
section_refused twice '## [0.4.2] - 2026-11-05

### Highlights

- A highlight.

### Fixed

- A fix.

### Fixed

- Another fix.' 'a heading out of order'
section_refused internal '## [0.4.2] - 2026-11-05

### Highlights

- A highlight.

### Internal

- CI runs the shell tests.' 'an unknown heading'
section_refused no-highlights '## [0.4.2] - 2026-11-05

### Fixed

- A fix.' 'has no ### Highlights'
section_refused six-highlights '## [0.4.2] - 2026-11-05

### Highlights

- One.
- Two.
- Three.
- Four.
- Five.
- Six.' 'has 6 highlights, five at most'
section_refused marker '## [0.4.2] - 2026-11-05

### Highlights

<!-- Write one to five highlights here as bullets, then delete this line. -->

### Fixed

- A fix.' 'the highlights are not written yet'
section_refused empty-heading '## [0.4.2] - 2026-11-05

### Highlights

- A highlight.

### Fixed

### Security

- A hardening.' '### Fixed has no bullet'
section_refused section-bullet "## [0.4.2] - 2026-11-05

### Highlights

- ${long}." 'a bullet over 200 characters'
section_refused repeated-highlight '## [0.4.2] - 2026-11-05

### Highlights

- Nodes keep their identity.

### Fixed

- Nodes keep their identity.' 'a highlight that repeats the bullet on line 13'
section_refused repeated-before-upgrade '## [0.4.2] - 2026-11-05

### Before you upgrade

- Build the templates first.

### Highlights

- Build the templates first.' 'a highlight that repeats the bullet on line 9'
repo highlight-in-other-words '## [0.4.2] - 2026-11-05

### Highlights

- Nodes stay who they are.

### Fixed

- Nodes keep their identity through a rename.'
run highlight-in-other-words check
same 'highlight in other words: passes' 0 "${status}"
repo unreleased-lines
printf '# Changelog\n\n## [Unreleased]\n\n- A line.\n\n%s\n' "${released}" > "${root}/unreleased-lines/docs/changelog.md"
run unreleased-lines check
same 'unreleased lines: refused' 1 "${status}"
mentions 'unreleased lines: says why' '[Unreleased] stays empty' "${out}"

repo several
fragment several zebra '### Added

- First committed.

### Internal

- CI runs faster.'
fragment several apple '### Fixed

- Second committed.

### Before you upgrade

- Read this first.'
fragment several mango '### Added

- Third committed.'
run several unreleased
same 'unreleased: grouped, without Highlights or Internal' '
### Before you upgrade

- Read this first.

### Added

- First committed.
- Third committed.

### Fixed

- Second committed.' "${out}"
files_in several
same 'unreleased: leaves the fragments' 3 "${count}"
printf '### Fixed\n\n- Not committed.\n' > "${root}/several/docs/changes/aaa.md"
run several fold 0.5.0 2026-11-07
same 'fold: succeeds' 0 "${status}"
section_of several 0.5.0 0.4.2
same 'fold: section in order' '## [0.5.0] - 2026-11-07

### Before you upgrade

- Read this first.

### Highlights

<!-- Write one to five highlights here as bullets, then delete this line. -->

### Added

- First committed.
- Third committed.

### Fixed

- Second committed.
- Not committed.

## [0.4.2] - 2026-11-05' "${text}"
files_in several
same 'fold: fragments deleted' 0 "${count}"
run several check
same 'fold: check refuses the unwritten highlights' 1 "${status}"
mentions 'fold: names the highlights' 'the highlights are not written yet' "${out}"

repo stopped
fragment stopped good '### Fixed

- A good line.'
fragment stopped bad 'A line without a bullet.'
changelog_of stopped
before=${text}
run stopped fold 0.4.3 2026-11-06
same 'bad fragment: fold refused' 1 "${status}"
mentions 'bad fragment: names the file and line' 'docs/changes/bad.md:1: not a heading' "${out}"
changelog_of stopped
same 'bad fragment: changelog unchanged' "${before}" "${text}"
files_in stopped
same 'bad fragment: fragments stay' 2 "${count}"

repo none
changelog_of none
before=${text}
run none fold 0.4.3 2026-11-06
same 'no fragments: refused' 1 "${status}"
mentions 'no fragments: says so' 'no changelog lines' "${out}"
changelog_of none
same 'no fragments: changelog unchanged' "${before}" "${text}"
fragment none ci '### Internal

- CI runs faster.'
run none fold 0.4.3 2026-11-06
same 'only internal: refused' 1 "${status}"
files_in none
same 'only internal: fragment stays' 1 "${count}"

repo again
fragment again line '### Fixed

- A line.'
run again fold 0.4.2 2026-11-06
same 'existing version: refused' 1 "${status}"
mentions 'existing version: says so' 'section for 0.4.2 already' "${out}"
files_in again
same 'existing version: fragment stays' 1 "${count}"
run again fold v0.4.3 2026-11-06
same 'bad version: refused' 1 "${status}"
run again fold 0.4.3 06.11.2026
same 'bad date: refused' 1 "${status}"

repo links
page links clusters "# Clusters

## The cluster's machines

## Firewall
## Firewall"
fragment links good '### Added

- Machines are sized ([clusters.md](clusters.md#the-clusters-machines)), firewalled ([clusters.md](clusters.md#firewall-1)) and listed ([clusters.md](clusters.md)).
- The [Semantic Versioning](https://semver.org/) rules hold.'
run links check
same 'links: a page, its headings and a web address pass' 0 "${status}"
link_refused() {
    repo "$1"
    page "$1" clusters '## Machines'
    fragment "$1" bad "### Added

- A line ($2)."
    run "$1" check
    same "$1: refused" 1 "${status}"
    mentions "$1: says why" "$3" "${out}"
}
link_refused missing-page '[upgrading.md](upgrading.md#steps)' 'upgrading.md, which is not a page in docs/'
link_refused missing-anchor '[clusters.md](clusters.md#firewall)' 'clusters.md#firewall, an anchor no heading of clusters.md makes'
link_refused outside-docs '[README](../README.md)' 'neither a web address nor a page in docs/'
section_refused section-link "## [0.4.2] - 2026-11-05

### Highlights

- Old highlight ([install.md](install.md#steps))." 'install.md, which is not a page in docs/'

repo notes "## [0.4.2] - 2026-11-05

### Highlights

- Machines ([clusters.md](clusters.md#machines)), installs ([install.md](install.md)) and [Semantic Versioning](https://semver.org/spec.md).

### Fixed

- Old line.

## [0.4.1] - 2026-11-01

### Highlights

- Older highlight."
page notes clusters '## Machines'
page notes install '# Install'
printf '%s\n' '# Kubehenge' '' '> **Alpha. Do not use it in production.**' > "${root}/notes/README.md"
run notes notes 0.4.2
same 'notes: status' 0 "${status}"
same 'notes: alpha warning, then the section with web links' '> **Alpha. Do not use it in production.**

### Highlights

- Machines ([clusters.md](https://kubehenge.dev/docs/clusters#machines)), installs ([install.md](https://kubehenge.dev/docs/install)) and [Semantic Versioning](https://semver.org/spec.md).

### Fixed

- Old line.' "${out}"
run notes notes 0.4
same 'notes: a version that only begins another one has no section, not the 0.4.2 one' 1 "${status}"
mentions 'notes: no section says so' 'has no section for 0.4' "${out}"
run notes notes 0.4.1
mentions 'notes: the last section ends at the file, without the one before it' '- Older highlight.' "${out}"
rm "${root}/notes/README.md"
run notes notes 0.4.2
same 'notes: no alpha warning before 1.0.0 fails, not a release page without it' 1 "${status}"
mentions 'notes: no alpha warning says so' 'README.md has no alpha warning' "${out}"

if [ "${failures}" -gt 0 ]; then
    printf '%s failed\n' "${failures}"
    exit 1
fi
echo "changelog: ok (${passes} checks)"
