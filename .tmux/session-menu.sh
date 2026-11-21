#!/usr/bin/env bash
set -e

sessions=$(tmux list-sessions -F '#{session_id}')
menu=(-OM -T Sessions -x R -y S -c "$1")

while IFS= read -r session_id; do
    name=$(tmux display-message -p -t "$session_id" '#{session_name}')
    menu+=(" ${name//#/##}" '' "switch-client -t '$session_id'")
done <<< "$sessions"

tmux display-menu "${menu[@]}"
