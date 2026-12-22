#!/bin/sh
# third_party_notices.sh [out] — writes the third-party notices of the kavun binary to out (THIRD_PARTY_NOTICES by
# default), as every release archive carries them: the licence and NOTICE files of every module linked into
# ./cmd/kavun on each release platform (linux, windows, darwin — the set differs by platform), found by Google's
# go-licenses, and the licence of the Go standard library. Kavun's own LICENSE and NOTICE ship beside it.
#
# Fails, writing nothing, when a module's licence is not permissive (go-licenses' forbidden, restricted and reciprocal
# types) or cannot be identified. GO_LICENSES names a go-licenses binary to use instead of installing v2.0.1.
set -eu

out=${1:-THIRD_PARTY_NOTICES}
platforms="linux windows darwin"
work=$(mktemp -d "${TMPDIR:-/tmp}/kavun-notices.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'rm -rf "$work"; exit 130' INT
trap 'rm -rf "$work"; exit 143' TERM

# go-licenses, built for this machine (not with go run: GOOS, set below for the module set, would cross-build it)
go_licenses=${GO_LICENSES:-}
if [ -z "$go_licenses" ]; then
	env -u GOOS -u GOARCH GOBIN="$work/bin" go install github.com/google/go-licenses/v2@v2.0.1
	go_licenses=$work/bin/go-licenses
fi

# the Go root of the toolchain go uses here (GOTOOLCHAIN and go.mod's toolchain line included), exported for
# go-licenses: it tells the standard library apart by this path, and a go-licenses built by another toolchain would
# otherwise take its own
goroot=$(go env GOROOT)
export GOROOT="$goroot"
go_license=$goroot/LICENSE
[ -f "$go_license" ] || go_license=$goroot/../LICENSE # Homebrew keeps it beside libexec, the GOROOT
if [ ! -f "$go_license" ]; then
	echo "third_party_notices.sh: no LICENSE in the Go root $goroot" >&2
	exit 1
fi

# run <log> <command…>: the command with its log (go-licenses warns of every package with assembly) kept aside, shown
# only when it fails
run() {
	log=$1
	shift
	if ! "$@" 2>"$log"; then
		cat "$log" >&2
		exit 1
	fi
}

for goos in $platforms; do
	run "$work/check-$goos.log" env GOOS="$goos" "$go_licenses" check ./cmd/kavun \
		--disallowed_types=forbidden,restricted,reciprocal,unknown
	run "$work/save-$goos.log" env GOOS="$goos" "$go_licenses" save ./cmd/kavun \
		--ignore github.com/jokruger/kavun --save_path "$work/$goos"
	run "$work/report-$goos.log" env GOOS="$goos" "$go_licenses" report ./cmd/kavun \
		--ignore github.com/jokruger/kavun >>"$work/report.csv"
done

{
	echo "Third-party notices for kavun"
	echo
	echo "The kavun binary includes the Go standard library and the modules listed below. Their licences and NOTICE"
	echo "files follow, as their terms require. Kavun's own licence is in LICENSE, its notices in NOTICE."
	echo
	echo "Package, licence and source:"
	echo
	sort -u "$work/report.csv" | awk -F, '{ printf "  %s — %s — %s\n", $1, $3, $2 }'
	echo
	echo "================================================================================"
	echo "Go standard library (https://go.dev)"
	echo "================================================================================"
	echo
	awk 1 "$go_license" # awk 1: each file ends in a line break
	for dir in $(cd "$work" && for goos in $platforms; do
		[ -d "$goos" ] && (cd "$goos" && find . -type f -exec dirname {} \;)
	done | sed 's|^\./||' | sort -u); do
		on=""
		for goos in $platforms; do
			[ -d "$work/$goos/$dir" ] && on="$on${on:+, }$goos"
		done
		[ "$on" = "linux, windows, darwin" ] && on="" || on=" (on $on)"
		echo
		echo "================================================================================"
		echo "$dir$on"
		echo "================================================================================"
		for goos in $platforms; do
			if [ -d "$work/$goos/$dir" ]; then
				for f in $(cd "$work/$goos/$dir" && find . -maxdepth 1 -type f | sed 's|^\./||' | sort); do
					echo
					awk 1 "$work/$goos/$dir/$f"
				done
				break
			fi
		done
	done
} >"$work/out"

mv "$work/out" "$out"
echo "wrote $out"
