#!/usr/bin/env bash
# Prints true when the commits after base change nothing but Inkuna's
# version, as a release pull request does, and false otherwise. CI then
# skips the jobs that build and test that commit, which run again on main
# once it merges and on the release's tag (CONTRIBUTING.md, Releasing).
#
# The version lives in three files, which a dependency upgrade also changes,
# so each must be the same as on base once its version is set aside, they
# must be the only files changed, and they must all give the same version,
# which package_test.go would otherwise be the one to check. Anything this
# cannot read is not a version bump, so CI runs.
set -euo pipefail

base="$1"
head="${2:-HEAD}"

answer() {
	echo "$1"
	exit 0
}

changed="$(git diff --name-only "$base" "$head")" || answer false
[ -n "$changed" ] || answer false
while IFS= read -r file; do
	case "$file" in
	wails.json | frontend/package.json | frontend/package-lock.json) ;;
	*) answer false ;;
	esac
done <<<"$changed"

# same reports whether file is the same at base and head once filter has
# removed its version.
same() {
	local file="$1" filter="$2" before after
	before="$(git show "$base:$file" | jq -S "$filter")" || return 1
	after="$(git show "$head:$file" | jq -S "$filter")" || return 1
	[ "$before" = "$after" ]
}

same wails.json 'del(.info.productVersion)' || answer false
same frontend/package.json 'del(.version)' || answer false
same frontend/package-lock.json 'del(.version, .packages[""].version)' || answer false

versions="$(
	git show "$head:wails.json" | jq -r '.info.productVersion'
	git show "$head:frontend/package.json" | jq -r '.version'
	git show "$head:frontend/package-lock.json" | jq -r '.version, .packages[""].version'
)" || answer false
[ "$(sort -u <<<"$versions" | wc -l | tr -d ' ')" = 1 ] || answer false
answer true
