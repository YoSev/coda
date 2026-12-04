#!/usr/bin/env python3
"""Sample coda third-party catalog, implemented in Python 3 (stdlib only).

Protocol:
  stdin  -> {"fn": "...", "args": {...}, "store"?: {...}, "secrets"?: {...}}  then EOF
  stdout <- {"result": <any json>}  |  {"error": "<message>"}   (nothing else!)
  stderr <- logs
  exit   0 = stdout is parsed, anything else = failure

Try it without coda:
  echo '{"fn":"greet","args":{"name":"Alice"}}' | ./catalog.py
"""
import json
import sys
import time


def log(*parts):
    print("[catalog.py]", *parts, file=sys.stderr)


def respond_result(result):
    print(json.dumps({"result": result}, separators=(",", ":")))


def respond_error(message):
    print(json.dumps({"error": message}, separators=(",", ":")))


def main():
    request = json.load(sys.stdin)  # read the whole request until EOF
    fn = request.get("fn")
    args = request.get("args") or {}

    log(f"called fn={fn}")

    # returns its args unchanged
    if fn == "echo":
        respond_result(args)

    # {"name": "Alice"} -> {"greeting": "Hello, Alice!"}
    elif fn == "greet":
        name = args.get("name")
        if not name:
            respond_error("missing argument: name")
        else:
            respond_result({"greeting": f"Hello, {name}!"})

    # keys of the store coda sent (needs sendStore: true), [] otherwise
    elif fn == "storeKeys":
        respond_result(sorted((request.get("store") or {}).keys()))

    # {"key": "apiToken"} -> true/false, whether coda sent that secret (needs sendSecrets: true)
    elif fn == "hasSecret":
        key = args.get("key") or ""
        respond_result(key in (request.get("secrets") or {}))

    # {"seconds": 2} -> sleeps, then returns "done"; use it to try timeouts
    elif fn == "sleep":
        time.sleep(float(args.get("seconds") or 1))
        respond_result("done")

    # always answers with a protocol error
    elif fn == "fail":
        respond_error("this function always fails")

    # writes to stderr and exits non-zero, like a crashing program
    elif fn == "crash":
        print("something went badly wrong", file=sys.stderr)
        sys.exit(3)

    # {"key": "apiToken"} -> prints that secret to stderr and crashes; coda must redact it
    elif fn == "leakSecret":
        key = args.get("key") or ""
        secret = (request.get("secrets") or {}).get(key) or ""
        print(f"oops, the secret is {secret}", file=sys.stderr)
        sys.exit(1)

    else:
        respond_error(f"unknown function: {fn}")


if __name__ == "__main__":
    main()
