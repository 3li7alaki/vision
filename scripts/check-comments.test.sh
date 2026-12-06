#!/usr/bin/env bash
# check-comments.sh on a throwaway repo: a header, a directive, a linked constraint and a
# ponytail shortcut marker pass, a bare explaining comment fails, and an unchanged
# tree passes.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
git init -q && git -c user.name=t -c user.email=t@t commit -q --allow-empty -m base
printf '//go:build linux\n\n// Header: what this file is for.\npackage x\n\n//go:generate true\n\n// Vendor bug: https://example.com/issue/1\n// second line of that block.\nfunc a() {}\n\n// explains a hack\nfunc b() {}\n\n// shortcut: one pass only, add a second when files pass 10k lines\nfunc c() {}\n' > x.go
git add x.go && git -c user.name=t -c user.email=t@t commit -q -m add
out=$("$here/check-comments.sh" HEAD~1) && { echo "FAIL: bare comment passed"; exit 1; }
[ "$(echo "$out" | grep -c '^x.go:')" = 1 ] || { echo "FAIL: flagged $out"; exit 1; }
echo "$out" | grep -q '^x.go:12: // explains a hack$' || { echo "FAIL: wrong line: $out"; exit 1; }
"$here/check-comments.sh" HEAD > /dev/null || { echo "FAIL: unchanged tree failed"; exit 1; }
echo "check-comments: ok"
