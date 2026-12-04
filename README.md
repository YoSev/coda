# coda

A lightweight, embeddable workflow engine for Go. Workflows are plain JSON (or YAML) documents: a set of operations linked by `onSuccess` / `onFail`, sharing data through a store. Coda knows nothing about where a workflow comes from, so it fits behind any workflow builder, API or CLI.

- **Small footprint:** a library, no server, no database.
- **Batteries included:** file, HTTP, S3, hashing, string, math, time, OS, messaging and AI functions.
- **Extensible without redeploying:** call functions of external programs in any language through the [third-party protocol](#third-party-functions).
- **Validated input:** every workflow is checked against a generated JSON schema before it runs.

> This project is work in progress. Expect breaking changes between minor versions.

## Contents

- [Installation](#installation)
- [Quick start](#quick-start)
- [Workflow format](#workflow-format)
- [Flow control](#flow-control)
- [Variables](#variables)
- [Store and secrets](#store-and-secrets)
- [Output: logs and stats](#output-logs-and-stats)
- [Functions](#functions)
- [Third-party functions](#third-party-functions)
- [Schema validation](#schema-validation)
- [Go API](#go-api)
- [Development](#development)

## Installation

```bash
go get github.com/yosev/coda
```

## Quick start

```go
package main

import (
	"fmt"

	"github.com/yosev/coda"
)

const workflow = `{
  "coda": { "logs": true },
  "store": { "name": "world" },
  "operations": {
    "greet": {
      "entrypoint": true,
      "action": "string.upper",
      "params": { "value": "hello ${store.name}" },
      "store": "greeting"
    }
  }
}`

func main() {
	c, err := coda.New().FromJson(workflow)
	if err != nil {
		panic(err) // invalid workflow
	}
	if err := c.Run(); err != nil {
		panic(err) // an operation failed and had no onFail
	}
	out, _ := c.Marshal()
	fmt.Println(string(out)) // {"logs":[…],"store":{"greeting":"HELLO WORLD","name":"world"}}
}
```

## Workflow format

```json
{
  "coda":       { "logs": true, "stats": true, "extended": false },
  "store":      { "user": { "name": "Alice" } },
  "secrets":    { "apiToken": "…" },
  "operations": {
    "<operation id>": { "action": "…", "params": { … }, … }
  }
}
```

| Field | Required | Description |
|---|---|---|
| `coda` | no | Output settings, see [Output](#output-logs-and-stats). |
| `store` | no | Initial data. Operations read it through [variables](#variables) and write their results into it. |
| `secrets` | no | Credentials. Readable through variables like the store, but never part of the output. |
| `operations` | yes | The operations, keyed by a unique id. |

### Operation fields

| Field | Type | Description |
|---|---|---|
| `action` | string | **Required.** The function to run, e.g. `http.request`. See [Functions](#functions). |
| `params` | object | Parameters of the function. Values may contain [variables](#variables). |
| `store` | string | Where to put the result in the store. Dots create nested paths: `"user.address"`. |
| `entrypoint` | boolean | Marks the first operation. Exactly one operation must have it. |
| `onSuccess` | string | Id of the operation to run next when this one succeeds. |
| `onFail` | string | Id of the operation to run next when this one fails. |
| `async` | boolean | Run in the background and continue with `onSuccess` right away. |

## Flow control

A run starts at the `entrypoint` operation and follows `onSuccess` or `onFail` until an operation has no next step.

- An operation **fails** if its function returns an error: a failed HTTP request, a missing file, a timeout, a comparison that is false, …
- A failure **with** `onFail` continues there. The run itself still succeeds.
- A failure **without** `onFail` ends the run, and `Run()` returns the error.
- Links are checked before the run: an `onSuccess` / `onFail` pointing to a missing operation or to itself is rejected.

### Branching (if / else)

`utils.compare` succeeds when the comparison is true and fails when it is false, so `onSuccess` is the *then* and `onFail` the *else* branch:

```json
"isAdult": {
  "action": "utils.compare",
  "params": { "left": "${store.user.age}", "operator": "gte", "right": 18 },
  "onSuccess": "allow",
  "onFail": "deny"
}
```

Operators: `eq`, `ne`, `gt`, `gte`, `lt`, `lte`, `contains`, `empty`, `not_empty` (`right` is not needed for the last two).

### Async operations

An `async` operation runs in the background while the workflow continues immediately with its `onSuccess`. Its result is stored when it finishes, and its outcome is logged then too. It may finish after `Run()` has returned.

## Variables

Parameters reference data with `${path}`. The path is evaluated against the workflow document with [gjson syntax](https://github.com/tidwall/gjson/blob/master/SYNTAX.md):

```json
"params": {
  "url": "${store.url}",
  "token": "${secrets.apiToken}",
  "first": "${store.items.0.name}"
}
```

- **A value that is only a variable keeps its type:** `"${store.user}"` passes the whole object, `"${store.count}"` a number.
- **A variable inside a longer string is inserted as text:** `"Hello ${store.user.name}!"`.
- Every parameter accepts a variable, whatever its declared type.

### Filters

Filters transform a value and can be chained with `|`. Arguments follow a `:`.

```json
"value": "${store.ip | split:. | join:-}"
"value": "${store.content | sha256}"
"value": "${store.name | trim | lower}"
```

| Filter | Description |
|---|---|
| `string` | Convert to a string. |
| `upper`, `lower`, `trim` | Change case, trim whitespace. |
| `substring:start:end` | Part of a string or array; `end` is optional. |
| `split:delimiter` | Split a string into an array (default delimiter `.`). |
| `join:delimiter` | Join an array into a string (default delimiter `,`). |
| `replace:old:new` | Replace text in a string, or in every string of an array. |
| `md5`, `sha1`, `sha256`, `sha512` | Hash a string (hex). |
| `base64Encode`, `base64Decode`, `base64DecodeAsByteArray` | Base64 encoding. |
| `jsonEncode`, `jsonDecode` | Convert between a value and its JSON string. |

## Store and secrets

- An operation's result is written to the store under the key given by its `store` field. Without `store`, the result is discarded.
- `store` paths with dots write into nested objects: `"store": "user.address"` sets `store.user.address`.
- Later operations read results with `${store.<key>}`.
- `secrets` are read the same way (`${secrets.<key>}`) but never appear in the output.

## Output: logs and stats

`Marshal()` returns the store, plus logs and stats if enabled in `coda`:

| Setting | Adds |
|---|---|
| `logs` | A log entry for the run and for every executed operation. |
| `stats` | Counters and runtimes. |
| `extended` | The `coda` settings and the `operations` themselves. |

`Marshal()` answers in the format of the input: JSON for `FromJson`, YAML for `FromYaml`.

### Log entries

```json
{"type": "info", "time": "2026-12-04T19:58:13.102136+01:00", "message": "found 5 operations"}
{"type": "operation", "time": "…", "message": "operation 'greet' (thirdparty: greet) succeeded after 33.2ms",
 "operation": "greet", "action": "thirdparty.call", "name": "thirdparty: greet", "duration_ms": 33.201}
{"type": "operation", "time": "…", "message": "operation 'slow' (thirdparty: sleep) failed after 502.4ms",
 "outcome": "failure", "error": "third-party bash (fn \"sleep\") timed out after 500ms: …",
 "operation": "slow", "action": "thirdparty.call", "name": "thirdparty: sleep", "duration_ms": 502.41}
```

| Field | Description |
|---|---|
| `type` | `info` for messages about the run, `operation` for an executed operation. |
| `time`, `message` | When and what. |
| `outcome`, `error` | Only on failure: `outcome` is `failure` and `error` says why. **No `outcome` means success.** |
| `operation`, `action`, `name` | The operation's id, its function and a readable name. |
| `duration_ms` | Runtime of the operation. |
| `async` | Set for async operations. |

### Stats

`coda_runtime_total_ms`, `operations_runtime_total_ms`, `operations_total`, `operations_successful_total`, `operations_failed_total`, `operations_blacklisted_total`, `variables_total`, `variables_successful_total`, `variables_failed_total`.

## Functions

`*` marks required parameters. Parameters without a type are strings.

### File

| Action | Description | Parameters |
|---|---|---|
| `file.read` | Read a file | `source`* |
| `file.write` | Write content to a file | `destination`*, `value`* |
| `file.open` | Open a file with its default application (`open` on macOS, `xdg-open` on Linux, `rundll32` on Windows); returns the absolute path | `source`* |
| `file.copy` | Copy a file | `source`*, `destination`* |
| `file.move` | Move a file | `source`*, `destination`* |
| `file.delete` | Delete a file | `source`* |
| `file.size` | Size of a file | `source`* |
| `file.modified` | Modification time (unix ms) | `source`* |
| `s3.upload` | Upload a file or folder to an S3-compatible bucket | `endpoint`*, `bucket`*, `region`*, `key_id`*, `key_secret`*, `local_path`*, `remote_path`, `remote_prefix`, `invisible_files` (boolean) |
| `s3.download` | Download a file or folder from S3 | `endpoint`*, `bucket`*, `region`*, `key_id`*, `key_secret`*, `local_path`*, `remote_path` |

### HTTP

| Action | Description | Parameters |
|---|---|---|
| `http.request` | HTTP request | `url`*, `method`* (`GET` `POST` `PUT` `PATCH` `DELETE`), `headers` (object), `body` (any) |
| `http.multipart` | multipart/form-data request with automatic file handling | `url`*, `method`* (`POST` `PUT` `PATCH`), `headers` (object), `body`* (object) |

### String and JSON

| Action | Description | Parameters |
|---|---|---|
| `string` | Return the value as is | `value`* |
| `string.resolve` | Resolve a value, useful for dynamic values | `value`* (any) |
| `string.upper` / `string.lower` | Change case | `value`* |
| `string.camel` / `string.snake` / `string.kebab` | Convert case style | `value`* |
| `string.reverse` | Reverse the characters | `value`* |
| `string.trim` | Trim whitespace or given characters | `value`*, `delimiter` |
| `string.split` | Split into an array | `value`*, `delimiter` |
| `string.join` | Join an array into a string | `value`* (array), `delimiter` |
| `string.match.regex` | Check a string against a regex | `value`*, `regex`* |
| `json.encode` | Encode a value to a JSON string | `value`* (any) |
| `json.decode` | Decode a JSON string | `value`* |

### Hash

| Action | Description | Parameters |
|---|---|---|
| `hash.md5` / `hash.sha1` / `hash.sha256` / `hash.sha512` | Hash a string | `value`* |
| `hash.base64.encode` / `hash.base64.decode` | Base64 | `value`* |

### Math

| Action | Description | Parameters |
|---|---|---|
| `math.inc` / `math.dec` | Increment / decrement | `value`* (number), `amount` (number) |
| `math.multiply` / `math.divide` / `math.modulo` | Multiply / divide / modulo | `value`* (number), `amount` (number) |

### Time

| Action | Description | Parameters |
|---|---|---|
| `time.datetime` | Current time formatted with a Go layout, e.g. `2006-01-02 15:04:05` | `value`* |
| `time.timestamp.sec` / `.milli` / `.micro` / `.nano` | Current unix timestamp | — |
| `time.sleep` | Pause | `value`* (integer, ms) |

### OS and I/O

| Action | Description | Parameters |
|---|---|---|
| `os.exec` | Run a command; returns `stdout`, `stderr` and `code` | `command`*, `arguments`* (array) |
| `os.env.get` | Read an environment variable | `value`* |
| `os.name` / `os.arch` | Operating system / architecture | — |
| `io.stdout` / `io.stderr` | Write a string | `value`* |

### Messaging, AI, utils, third party

| Action | Description | Parameters |
|---|---|---|
| `message.shoutrrr` | Send a notification via [Shoutrrr](https://containrrr.dev/shoutrrr/) | `urls`* (array), `message`*, `parameters` (object) |
| `ai.openai` | AI request | `prompt`*, `model`*, `api_key`*, `system`, `attachments` (array) |
| `utils.compare` | Compare two values, see [Branching](#branching-if--else) | `left`* (any), `operator`*, `right` (any) |
| `thirdparty.call` | Call a function of an external program, see [Third-party functions](#third-party-functions) | `command`*, `fn`*, `arguments` (array), `args` (object), `sendStore` (boolean), `sendSecrets` (boolean), `timeout` (integer, ms), `workdir` |

## Third-party functions

`thirdparty.call` runs a function of an external program, a "catalog" written in any language. Coda starts the program for every call, sends one JSON request on stdin and reads one JSON response from stdout. New functions can be added without rebuilding the program that embeds Coda.

```json
"lookup": {
  "action": "thirdparty.call",
  "params": {
    "command": "python3",
    "arguments": ["/opt/catalogs/crm/main.py"],
    "fn": "findCustomer",
    "args": { "id": "${store.input.id}" },
    "sendStore": false,
    "sendSecrets": true,
    "timeout": 30000,
    "workdir": "/opt/catalogs/crm"
  },
  "store": "customer",
  "onFail": "notifySupport"
}
```

| Parameter | Description |
|---|---|
| `command`, `arguments` | The program to start. No shell is involved. |
| `fn` | The function to call. |
| `args` | Arguments for the function (default `{}`). |
| `sendStore` | Send a snapshot of the store with the request (default `false`). |
| `sendSecrets` | Send the secrets with the request (default `false`). |
| `timeout` | Milliseconds until the program is killed (default `60000`). |
| `workdir` | Working directory of the program. |

The `result` of the response is stored under the operation's `store` key, like any other function's result.

### Protocol

```
stdin  → {"fn": "findCustomer", "args": {…}, "store": {…}, "secrets": {…}}   then EOF
stdout ← {"result": <any JSON>}   or   {"error": "<message>"}
stderr ← logs, free form
exit   0 = stdout is read, anything else = failure
```

A catalog must:

1. Read the request from **stdin** until EOF. `store` and `secrets` are only present when the operation sends them.
2. Write **exactly one JSON object** to **stdout**: `{"result": …}` on success or `{"error": "…"}` on failure. Nothing else may go to stdout.
3. Write logs to **stderr**.
4. Exit with code **0**. A non-zero exit code fails the operation, using stderr as the error message.

The operation fails when the program cannot be started, runs past its timeout, exits non-zero, answers with `error`, writes invalid JSON or neither `result` nor `error`, or writes more than 16 MB. A failure follows `onFail` like any other.

A minimal catalog in Python:

```python
#!/usr/bin/env python3
import sys, json

def find_customer(args):
    return {"id": args["id"], "name": "Alice"}

FUNCTIONS = {"findCustomer": find_customer}

req = json.load(sys.stdin)
try:
    print(json.dumps({"result": FUNCTIONS[req["fn"]](req.get("args", {}))}))
except Exception as e:
    print(json.dumps({"error": str(e)}))
```

[`_test/thirdparty/catalog.sh`](_test/thirdparty/catalog.sh) is a complete example in bash, and [`_test/thirdparty/workflow.json`](_test/thirdparty/workflow.json) a workflow using it. Run it from the repository root, since the script path is relative.

### Security

- A catalog runs with the same permissions as the process embedding Coda, and inherits its environment variables. Only run programs you trust. `os.exec` already allows running any command, so restrict who can submit workflows accordingly.
- Send the store and secrets only to operations that need them.
- Secret values are replaced with `***` in error messages, including the program's stderr.
- On timeout, the program and every process it started are killed (Linux/macOS).

## Schema validation

`FromJson` validates the workflow against a JSON schema generated from the registered functions. Unknown actions, unknown or missing parameters and wrong types are rejected before anything runs:

```
invalid JSON: operations.a.params: Additional property bogus is not allowed
invalid JSON: operations.a.params.operator: … must be one of the following: "eq", "ne", "gt", …
```

`Schema()` returns the schema, e.g. for editor autocompletion or a workflow builder. YAML input is not validated yet.

## Go API

| | |
|---|---|
| `coda.New()` | Create an engine instance. Use one instance per run. |
| `(*Coda).FromJson(string)` / `FromYaml(string)` | Load a workflow. `FromJson` validates it. |
| `(*Coda).Run()` | Execute the workflow. Returns an error if an operation failed without `onFail`. |
| `(*Coda).Marshal()` | The result: store, plus logs and stats if enabled. |
| `(*Coda).ToDto()` | The same result as a Go value. |
| `(*Coda).Blacklist(fn.FnCategory)` | Disable a category of functions for this run, e.g. `fn.FnCategoryOS`. Operations of that category fail. |
| `(*Coda).Schema()` | The JSON schema for workflows. |

Categories: `File`, `String`, `Time`, `I/O`, `Messaging`, `OS`, `HTTP`, `Hash`, `Math`, `AI`, `Utils`, `Third Party`.

## Development

```bash
make test   # go test -race -v ./...
```

The third-party tests need `bash` and [`jq`](https://jqlang.github.io/jq/); they are skipped if `jq` is missing.
