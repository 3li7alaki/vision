#!/usr/bin/env bash
# Fails when a change adds a Go comment line that is not a file header (above the package
# clause), a tool directive, part of a comment block carrying a URL (an external constraint),
# or a ponytail shortcut marker (`shortcut: <limit>, <when to upgrade>`, older `ponytail:`),
# which /ponytail-debt harvests into a ledger. Comments already in the tree pass, so the pile
# only shrinks. AGENTS.md has the rule: names and structure say what, the commit message or a
# record says why.
set -euo pipefail
base=${1:?usage: scripts/check-comments.sh <base-ref>}
found=0
while IFS= read -r file; do
  added=$(git diff -U0 --no-color "$base"...HEAD -- "$file" |
    awk '/^@@/ { split($3, a, ","); n = substr(a[1], 2); c = (a[2] == "" ? 1 : a[2]); for (i = 0; i < c; i++) print n + i }' | tr "\n" " ")
  [ -n "${added// /}" ] || continue
  hits=$(awk -v lines="$added" '
    BEGIN { split(lines, l, " "); for (i in l) want[l[i]] = 1 }
    { text[NR] = $0; com[NR] = $0 ~ /^[ \t]*\/\// && $0 !~ /^[ \t]*\/\/(go:|nolint|line )/ && $0 !~ /Code generated .* DO NOT EDIT/ }
    !pkg && /^package / { pkg = NR }
    END {
      for (n in want) {
        if (!com[n] || n + 0 < pkg) continue
        s = n; while (com[s - 1]) s--
        e = n; while (com[e + 1]) e++
        link = 0; for (i = s; i <= e; i++) if (text[i] ~ /https?:\/\/|\/\/ (shortcut|ponytail):/) link = 1
        if (!link) print FILENAME ":" n ": " text[n]
      }
    }' "$file" | sort -t: -k2,2n)
  if [ -n "$hits" ]; then echo "$hits"; found=1; fi
done < <(git diff --name-only --diff-filter=AM "$base"...HEAD -- '*.go')
if [ "$found" = 1 ]; then
  echo "new comment lines above. Say it with a name, a type or a test; put the why in the commit"
  echo "message or a decision record. Kept: a file header, a directive, or a constraint with a link."
  exit 1
fi
