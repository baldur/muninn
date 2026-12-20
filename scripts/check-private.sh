#!/bin/bash
# Privacy check: refuse personal data in the repository.
# Blocks real-looking email addresses, absolute home paths and data files.
# Invented test data uses example.com / example.org.
#
#   scripts/check-private.sh         staged files (the pre-commit hook: make hooks)
#   scripts/check-private.sh --all   every tracked file (CI)
set -euo pipefail

if [[ "${1:-}" == "--all" ]]; then
  files=$(git ls-files)
  show() { cat -- "$1"; }
else
  files=$(git diff --cached --name-only --diff-filter=ACM)
  show() { git show ":$1"; }
fi
[[ -z "$files" ]] && exit 0
fail=0

while IFS= read -r f; do
  case "$f" in
    *.mbox|*.db|*.sqlite|*.jsonl|*.npz|*.pst|*.eml)
      echo "check-private: data file: $f"; fail=1; continue ;;
  esac
  [[ "$f" == scripts/check-private.sh ]] && continue
  content=$(show "$f" 2>/dev/null) || continue
  emails=$(grep -Eo '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}' <<<"$content" \
    | grep -Evi '@(([a-z0-9-]+\.)*example\.(com|org|net)(\.[a-z]+)?|anthropic\.com|users\.noreply\.github\.com)$' \
    | grep -Ev '^(git@github\.com)$' || true)
  if [[ -n "$emails" ]]; then
    echo "check-private: email address in $f: $(head -1 <<<"$emails")"; fail=1
  fi
  if grep -Eq '/Users/[A-Za-z]|/home/[a-z]' <<<"$content"; then
    echo "check-private: absolute home path in $f"; fail=1
  fi
done <<<"$files"

if [[ $fail -ne 0 ]]; then
  echo "commit refused: keep personal data in the vault (git commit --no-verify only if you are sure)"
  exit 1
fi
