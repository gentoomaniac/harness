#!/bin/sh
# A fake judge, called as `judge.sh <packet> <round folder>`. It asks for changes while the page
# is still a draft, with the exact edit that fixes it, and approves once it is not. A real judge
# is a program that reads the packet (a script, a model call, a person's tool) and writes the
# same two files.
# This is a deliberate copy of examples/judge/judge.sh, so that this example runs on its own.
packet=$1
round=$2
if grep -q draft "$packet/page.txt"; then
	printf 'CHANGES REQUIRED\nThe title still says draft.\n' > "$round/verdict.md"
	cat > "$round/fixes.json" <<'FIXES'
{"steps": [{"id": "title", "kind": "edit", "file": "page.txt", "old": "draft", "new": "final"}]}
FIXES
else
	printf 'APPROVED\n' > "$round/verdict.md"
fi
