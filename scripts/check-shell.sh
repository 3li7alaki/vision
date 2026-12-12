#!/usr/bin/env bash
# Fails when a change adds a pipe into a reader that stops early (grep -q, -m or -l, head) in a
# shell script that sets pipefail. The reader exits on its first match, the writer still
# writing dies of SIGPIPE, and pipefail turns the pipeline into a failure, so an `if` reads "no
# match" on large input only. Feed the reader a redirect instead: grep -q x <<< "$var" or
# grep -q x < <(cmd). Lines already in the tree pass. Installed and kept in sync by dotfiles'
# repo-init: change the template there, not this copy.
set -euo pipefail
base=${1:?usage: scripts/check-shell.sh <base-ref> [head-ref]}
head=${2:-HEAD}

early='[|][[:space:]]*(grep[[:space:]]+(-[A-Za-z]*[qml]|--quiet|--silent|--max-count|--files-with-matches)|head([[:space:]]|$|[)]))'

found=0
while IFS= read -r file; do
  body=$(git show "$head:$file" 2>/dev/null) || continue
  case "$file" in
    *.sh|*.bash) ;;
    *.*) continue ;;
    *) [[ ${body%%$'\n'*} =~ ^#!.*(ba)?sh ]] || continue ;;
  esac
  [[ $body == *pipefail* ]] || continue
  added=$(git diff -U0 --no-color "$base" "$head" -- "$file" |
    awk '/^@@/ { split($3, a, ","); n = substr(a[1], 2); c = (a[2] == "" ? 1 : a[2]); for (i = 0; i < c; i++) print n + i }' | tr "\n" " ")
  [ -n "${added// /}" ] || continue
  hits=$(awk -v lines="$added" -v f="$file" -v early="$early" '
    BEGIN { split(lines, l, " "); for (i in l) if (l[i] != "") want[l[i]] = 1 }
    (NR in want) && $0 !~ /^[ \t]*#/ && $0 ~ early { print f ":" NR ": " $0 }' <<< "$body")
  if [ -n "$hits" ]; then echo "$hits"; found=1; fi
done < <(git diff --name-only --diff-filter=AM "$base" "$head")

if [ "$found" = 1 ]; then
  echo "new pipes above into a reader that stops early, under pipefail: on large input the writer"
  echo "dies of SIGPIPE and the pipeline fails. Capture first and redirect: out=\$(cmd); grep -q x <<< \"\$out\""
  echo "or grep -q x < <(cmd)."
  exit 1
fi
