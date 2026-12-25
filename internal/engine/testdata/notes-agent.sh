#!/usr/bin/env bash
# Stand-in coding agents that settle one open point of their contract over
# tw-note, using only what their prompts tell them.
prompt=$(cat)
tool=$(grep -o '[^ ]*\.notes/tw-note' <<<"$prompt" | head -1)
if grep -q "Your piece: Greeting" <<<"$prompt"; then
  "$tool" send 02 question "Which word do you end with?" || exit 1
  answer=$("$tool" wait 30)
  echo "$answer"
  mkdir -p greet
  tail -1 <<<"$answer" > greet/hello.txt
  git add -A && git commit -q -m "greet" || exit 1
else
  "$tool" wait 30 | grep "Which word" || exit 1
  "$tool" send 01 answer hello
  mkdir -p farewell
  echo bye > farewell/bye.txt
  git add -A && git commit -q -m "farewell" || exit 1
fi
echo "PROOF: settled it"
