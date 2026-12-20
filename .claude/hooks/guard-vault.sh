#!/bin/bash
# PreToolUse guard: keeps Claude's tools away from personal archive data.
#
# muninn's rule is that only local models read vault contents. This hook
# blocks any Bash/Read/Grep/Glob call whose input mentions a protected path,
# or runs a command that prints archive content. It errs on the side of
# blocking: a false positive costs a rephrase, a false negative leaks data.
#
# Extra personal patterns (one extended regex per line) can go in
# .claude/private-patterns.txt, which is gitignored.

input="$(cat)"
dir="$(cd "$(dirname "$0")/.." && pwd)"

patterns=(
  'muninn-vault'            # the default vault
  'MUNINN_VAULT'            # the vault named by env var
  '\.mbox'                  # raw mailbox exports
  '/finance(/|"|$| )'       # fin's default home
  'FIN_HOME'
  '\.machinefriends/tasks'  # MachineFriends' copies of task inputs and results
)
if [[ -f "$dir/private-patterns.txt" ]]; then
  while IFS= read -r line; do
    [[ -z "$line" || "$line" == \#* ]] && continue
    patterns+=("$line")
  done < "$dir/private-patterns.txt"
fi

for p in "${patterns[@]}"; do
  if grep -Eq -- "$p" <<<"$input"; then
    echo "Blocked by muninn privacy guard: this touches archive data (pattern: $p). Claude works on code and synthetic fixtures only; ask the user to run it." >&2
    exit 2
  fi
done

# Commands that print archive content, even without naming a path.
b='(^|[^A-Za-z0-9_-])([./A-Za-z0-9_-]*/)?'   # start of a command word, optional path
e='([^A-Za-z0-9_-]|$)'
content_cmds="${b}muninn +(ask|show|export|dump)${e}|${b}machinefriends +(show|wait|answer|log|diff)${e}|${b}fin +(txns|status|report|review|open|docs|payslips|profile|house|files|gaps|dupes)${e}|sqlite3 .*ledger"
if grep -Eq -- "$content_cmds" <<<"$input"; then
  echo "Blocked by muninn privacy guard: that command prints personal content. Only content-free commands (status, sources, inbox, coverage, --help, fin qa) are for Claude." >&2
  exit 2
fi
exit 0
