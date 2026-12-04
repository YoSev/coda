#!/usr/bin/env bash
# Sample coda third-party catalog, implemented in bash (requires jq).
#
# Protocol:
#   stdin  → {"fn": "...", "args": {...}, "store"?: {...}, "secrets"?: {...}}  then EOF
#   stdout ← {"result": <any json>}  |  {"error": "<message>"}   (nothing else!)
#   stderr ← logs
#   exit   0 = stdout is parsed, anything else = failure
#
# Try it without coda:
#   echo '{"fn":"greet","args":{"name":"Alice"}}' | ./catalog.sh
set -euo pipefail

request=$(cat)                                   # read the whole request until EOF
fn=$(jq -r '.fn' <<<"$request")
args=$(jq -c '.args // {}' <<<"$request")

log()            { echo "[catalog.sh] $*" >&2; }
respond_result() { jq -cn --argjson r "$1" '{result: $r}'; }
respond_error()  { jq -cn --arg e "$1" '{error: $e}'; }

log "called fn=$fn"

case "$fn" in
  # returns its args unchanged
  echo)
    respond_result "$args"
    ;;

  # {"name": "Alice"} → {"greeting": "Hello, Alice!"}
  greet)
    name=$(jq -r '.name // empty' <<<"$args")
    if [[ -z $name ]]; then
      respond_error "missing argument: name"
    else
      respond_result "$(jq -cn --arg n "$name" '{greeting: ("Hello, " + $n + "!")}')"
    fi
    ;;

  # keys of the store coda sent (needs sendStore: true), [] otherwise
  storeKeys)
    respond_result "$(jq -c '(.store // {}) | keys' <<<"$request")"
    ;;

  # {"key": "apiToken"} → true/false, whether coda sent that secret (needs sendSecrets: true)
  hasSecret)
    key=$(jq -r '.key // empty' <<<"$args")
    respond_result "$(jq -c --arg k "$key" '(.secrets // {}) | has($k)' <<<"$request")"
    ;;

  # {"seconds": 2} → sleeps, then returns "done"; use it to try timeouts
  sleep)
    sleep "$(jq -r '.seconds // 1' <<<"$args")"
    respond_result '"done"'
    ;;

  # always answers with a protocol error
  fail)
    respond_error "this function always fails"
    ;;

  # writes to stderr and exits non-zero, like a crashing program
  crash)
    echo "something went badly wrong" >&2
    exit 3
    ;;

  # {"key": "apiToken"} → prints that secret to stderr and crashes; coda must redact it
  leakSecret)
    key=$(jq -r '.key // empty' <<<"$args")
    echo "oops, the secret is $(jq -r --arg k "$key" '.secrets[$k] // empty' <<<"$request")" >&2
    exit 1
    ;;

  *)
    respond_error "unknown function: $fn"
    ;;
esac
