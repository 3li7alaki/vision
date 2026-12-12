#!/usr/bin/env bash
# Fails when a change adds a full-line comment that is not a file header (comments above the
# first line of code), a tool directive or annotation, part of a comment block carrying a URL
# (an external constraint), or a shortcut marker (`shortcut: <limit>, <when to upgrade>`, older
# `ponytail:`). Comments already in the tree pass, so the pile only shrinks. Names, types and
# tests say what; the commit message or a decision record says why. Also fails an added
# suppression (eslint-disable, @ts-expect-error, nolint, noqa, type: ignore, shellcheck
# disable...) with no reason on its own line, full-line or trailing. Installed and kept in sync
# by dotfiles' repo-init: change the template there, not this copy.
set -euo pipefail
base=${1:?usage: scripts/check-comments.sh <base-ref> [head-ref]}
head=${2:-HEAD}

style_of() {
  case "$1" in
    *.go|*.ts|*.tsx|*.mts|*.cts|*.js|*.jsx|*.mjs|*.cjs|*.rs|*.java|*.kt|*.swift|*.c|*.h|*.cc|*.cpp|*.hpp|*.cs|*.php|*.dart|*.scss) echo slash ;;
    *.sh|*.bash|*.zsh|*.py|*.rb|*.pl|*.ex|*.exs) echo hash ;;
    *.sql|*.lua|*.hs) echo dash ;;
    *.*) ;;
    *)
      local line=
      IFS= read -r line < <(git show "$head:$1" 2>/dev/null) || true
      if [[ $line =~ ^#!.*(sh|bash|zsh|python|ruby|perl) ]]; then echo hash; fi ;;
  esac
}

directive='^(go:|nolint|line [0-9]|eslint|biome-ignore|@|prettier-ignore|istanbul |c8 |<reference|type: ?ignore|noqa|pyright:|mypy:|ruff:|fmt: ?(on|off|skip)|pylint:|shellcheck |-\*-|#?(end)?region|Code generated|phpstan-|psalm-|webpackChunkName)'

supp='(eslint-disable|oxlint-disable|biome-ignore|@ts-ignore|@ts-expect-error|@ts-nocheck|nolint|type: ?ignore|noqa|pyright: ?ignore|pylint: ?disable|shellcheck +disable|@phpstan-ignore|@psalm-suppress|istanbul +ignore|c8 +ignore)'

found=0 unreasoned=0
while IFS= read -r file; do
  style=$(style_of "$file")
  [ -n "$style" ] || continue
  added=$(git diff -U0 --no-color "$base" "$head" -- "$file" |
    awk '/^@@/ { split($3, a, ","); n = substr(a[1], 2); c = (a[2] == "" ? 1 : a[2]); for (i = 0; i < c; i++) print n + i }' | tr "\n" " ")
  [ -n "${added// /}" ] || continue
  hits=$(git show "$head:$file" | awk -v lines="$added" -v style="$style" -v f="$file" -v directive="$directive" '
    BEGIN {
      split(lines, l, " "); for (i in l) if (l[i] != "") want[l[i]] = 1
      if (style == "slash") { open = "^[ \t]*(//|/\\*|\\*)"; mark = "^[ \t]*(//+|/\\*+|\\*+/?)[ \t]?" }
      else if (style == "hash") { open = "^[ \t]*#"; mark = "^[ \t]*#+[ \t]?" }
      else { open = "^[ \t]*--"; mark = "^[ \t]*--+[ \t]?" }
    }
    {
      text[NR] = $0
      bang = (NR == 1 && $0 ~ /^#!/)
      com[NR] = !bang && $0 ~ open
      if (com[NR]) { body = $0; sub(mark, "", body); dir[NR] = body ~ directive; blank[NR] = body ~ /^[ \t]*$/ }
      else if (!first && !bang && $0 !~ /^[ \t]*$/) first = NR
    }
    END {
      if (!first) first = NR + 1
      for (k in want) {
        n = k + 0
        if (!com[n] || n < first || dir[n] || blank[n]) continue
        s = n; while (com[s - 1] && !dir[s - 1]) s--
        e = n; while (com[e + 1] && !dir[e + 1]) e++
        keep = 0; for (i = s; i <= e; i++) if (text[i] ~ /https?:\/\/|(shortcut|ponytail):/) keep = 1
        if (!keep) print f ":" n ": " text[n]
      }
    }' | sort -t: -k2,2n)
  if [ -n "$hits" ]; then echo "$hits"; found=1; fi
  bare=$(git show "$head:$file" | awk -v lines="$added" -v style="$style" -v f="$file" -v supp="$supp" '
    BEGIN {
      split(lines, l, " "); for (i in l) if (l[i] != "") want[l[i]] = 1
      if (style == "slash") open = "(//+|/\\*+|^[ \t]*\\*)" ; else if (style == "hash") open = "#+"; else open = "--+"
    }
    (NR in want) && match($0, open "[ \t]*" supp) {
      tok = substr($0, RSTART, RLENGTH); rest = substr($0, RSTART + RLENGTH)
      if (tok ~ /eslint|oxlint|istanbul|c8/) ok = rest ~ /--[ \t]+[A-Za-z]/
      else if (tok ~ /biome-ignore/) ok = rest ~ /:[ \t]*[A-Za-z]/
      else if (tok ~ /@ts-/) ok = rest ~ /[A-Za-z]/
      else if (tok ~ /phpstan/) ok = rest ~ /\([^)]*[A-Za-z]/
      else if (tok ~ /psalm/) ok = rest ~ /^[ \t]+[^ \t]+[ \t]+[A-Za-z]/
      else ok = rest ~ /(\/\/|#|--)[ \t]*[A-Za-z]/
      if (!ok) print f ":" NR ": " $0
    }')
  if [ -n "$bare" ]; then echo "$bare"; unreasoned=1; fi
done < <(git diff --name-only --diff-filter=AM "$base" "$head")

if [ "$unreasoned" = 1 ]; then
  echo "new suppressions above with no reason. Say why on the same line, in the tool's own form:"
  echo "'-- reason' (eslint, oxlint, istanbul, c8), ': reason' (biome-ignore), words after @ts-*,"
  echo "'(reason)' (@phpstan-ignore), or a trailing '// reason' / '# reason' (nolint, noqa,"
  echo "type: ignore, pyright, pylint, shellcheck). Better still, fix what it silences."
fi
if [ "$found" = 1 ]; then
  echo "new comment lines above. Say it with a name, a type or a test; put the why in the commit"
  echo "message or a decision record. Kept: a file header, a directive, a constraint with a link,"
  echo "or a marker in the form 'shortcut: <the limit>, <when to upgrade>'."
fi
[ "$found" = 0 ] && [ "$unreasoned" = 0 ] || exit 1
