#!/bin/sh
# Prints the license and notice files of everything compiled into awsm, on any
# platform. GoReleaser ships the output in every archive, as those licenses ask.
set -eu

echo "awsm includes the following third-party software."
printf '\n==== Go standard library ====\n\n'
goroot=$(go env GOROOT)
# Homebrew keeps the license one level above GOROOT.
cat "$goroot/LICENSE" 2>/dev/null || cat "$goroot/../LICENSE"

# module|module dir|package dir, one line per package: a package can carry a
# license of its own, such as the singleflight copy inside the AWS SDK.
deps=$(for os in darwin linux windows; do
	GOOS=$os go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}|{{.Dir}}|{{$.Dir}}{{end}}{{end}}' . || exit 1
done)

echo "$deps" | cut -d'|' -f1,2 | sort -u | while IFS='|' read -r mod dir; do
	printf '\n==== %s ====\n\n' "$mod"
	files=$({ echo "$dir"; echo "$deps" | grep -F "$mod|" | cut -d'|' -f3; } | sort -u | while read -r d; do
		find "$d" -maxdepth 1 -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' -o -iname 'notice*' \)
	done)
	# Some modules only state their license in the README.
	[ -n "$files" ] || files=$(grep -li 'license' "$dir"/README*) || {
		echo "no license found for $mod" >&2
		exit 1
	}
	echo "$files" | while read -r f; do
		cat "$f"
		echo
	done
done
