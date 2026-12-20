#!/bin/sh
# A fake packet command: it collects the page into a packet folder and writes the summary a
# judge (and the sheet's `checks`) reads. A real project's packet command does the same job
# with its own build and checks.
# This is a deliberate copy of examples/judge/packet.sh, so that this example runs on its own.
mkdir -p out/packet
cp page.txt out/packet/page.txt
echo "build: PASS" > out/summary.txt
echo "OK packet ready missing=[]"
