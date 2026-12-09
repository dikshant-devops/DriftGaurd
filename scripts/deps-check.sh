#!/usr/bin/env bash
# Enforce the dependency-governance policy: every DIRECT module dependency in
# go.mod must come from the standard library or a vendor-official org.
# Transitive (// indirect) deps are allowed but scanned separately by
# govulncheck. See DEPENDENCIES.md.
set -euo pipefail

GO="${GO:-go}"

is_allowed() {
	case "$1" in
		github.com/hashicorp/*) return 0 ;;
		github.com/anthropics/*) return 0 ;;
		github.com/openai/*) return 0 ;;
		*) return 1 ;;
	esac
}

# Extract direct requires from go.mod: entries in a require(...) block or a
# single-line require, excluding any marked "// indirect".
direct_requires() {
	awk '
		/^require[[:space:]]*\(/ { inblk = 1; next }
		inblk && /^\)/           { inblk = 0; next }
		inblk && /\/\/ indirect/ { next }
		inblk && NF >= 1         { print $1; next }
		/^require[[:space:]]+[^(]/ && !/\/\/ indirect/ { print $2 }
	' go.mod
}

violations=0
while IFS= read -r path; do
	[ -z "$path" ] && continue
	if ! is_allowed "$path"; then
		echo "DISALLOWED direct dependency: $path"
		violations=$((violations + 1))
	fi
done < <(direct_requires)

if [ "$violations" -gt 0 ]; then
	echo "FAIL: $violations disallowed direct dependency(ies). Only stdlib + hashicorp/anthropics/openai are permitted." >&2
	exit 1
fi

echo "OK: all direct dependencies are within the governance allow-list."
