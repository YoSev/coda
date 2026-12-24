# coda

A lightweight, embeddable workflow engine for Go. Workflows are plain JSON (or YAML) documents: a set of operations linked by `onSuccess` / `onFail`, sharing data through a store. Coda knows nothing about where a workflow comes from, so it fits behind any workflow builder, API or CLI.

- **Small footprint:** a library, no server, no database.
- **Batteries included:** file, image, HTTP, S3, hashing, string, math, time, OS, messaging and AI functions.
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
  "coda":       { "logs": true, "logLevel": "info", "stats": true, "extended": false, "maxSteps": 10000 },
  "store":      { "user": { "name": "Alice" } },
  "secrets":    { "apiToken": "…" },
  "operations": {
    "<operation id>": { "action": "…", "params": { … }, … }
  }
}
```

| Field | Required | Description |
|---|---|---|
| `coda` | no | Output settings, see [Output](#output-logs-and-stats), and `maxSteps`, see [Loops](#loops-and-maxsteps). |
| `store` | no | Initial data. Operations read it through [variables](#variables) and write their results into it. |
| `secrets` | no | Credentials. Readable through variables like the store, but never part of the output. |
| `operations` | yes | The operations, keyed by a unique id. |

### Operation fields

| Field | Type | Description |
|---|---|---|
| `action` | string | **Required.** The function to run, e.g. `http.request`. See [Functions](#functions). |
| `params` | object | Parameters of the function. Values may contain [variables](#variables). |
| `store` | string | Where to put the result in the store. Dots create nested paths: `"user.address"`. |
| `secret` | string | Where to put the result in the secrets, like `store`: readable as `${secrets.<path>}`, never part of the output, masked in the logs (unless it is a plaintext secret). Both may be given. |
| `entrypoint` | boolean | Marks the first operation. Exactly one operation must have it. |
| `onSuccess` | string | Id of the operation to run next when this one succeeds. |
| `onFail` | string | Id of the operation to run next when this one fails. |
| `async` | boolean | Run in the background and continue with `onSuccess` right away. |
| `timeout` | integer | Milliseconds one attempt of the function may take. See [Timeouts and retries](#timeouts-and-retries). |
| `retry` | object | Try the function again when it fails: `{"max": 3, "delay": 500, "backoff": 2}`. See [Timeouts and retries](#timeouts-and-retries). |

## Flow control

A run starts at the `entrypoint` operation and follows `onSuccess` or `onFail` until an operation has no next step.

- An operation **fails** if its function returns an error: a failed HTTP request, a missing file, a timeout, a comparison that is false, …
- A failure **with** `onFail` continues there. The run itself still succeeds.
- A failure **without** `onFail` ends the run, and `Run()` returns the error.
- Links are checked before the run: an `onSuccess` / `onFail` pointing to a missing operation or to itself is rejected.
- `RunContext(ctx)` stops the run when `ctx` is canceled: no further operation starts, and the running ones receive the cancellation.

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

### Loops and maxSteps

Links may form loops, e.g. to poll until a condition holds. To stop workflows that loop forever by mistake, a run fails once it has executed `coda.maxSteps` operations (default `10000`).

```json
"poll":  { "action": "http.request", "params": { "url": "${store.statusUrl}", "method": "GET" }, "store": "status", "onSuccess": "done?" },
"done?": { "action": "utils.compare", "params": { "left": "${store.status.body.state}", "operator": "eq", "right": "done" }, "onSuccess": "next", "onFail": "wait" },
"wait":  { "action": "time.sleep", "params": { "value": 5000 }, "onSuccess": "poll" }
```

### Timeouts and retries

```json
"fetch": {
  "action": "http.request",
  "params": { "url": "${store.url}", "method": "GET" },
  "timeout": 5000,
  "retry": { "max": 3, "delay": 500, "backoff": 2 },
  "onFail": "notify"
}
```

| Field | Description |
|---|---|
| `timeout` | Milliseconds one attempt may take. When it expires the attempt fails with `timed out after …ms`. |
| `retry.max` | **Required in `retry`.** Number of retries after the first attempt. |
| `retry.delay` | Milliseconds to wait before the first retry (default `0`). |
| `retry.backoff` | Factor the delay grows by after every retry (default `1`, at least `1`). With the values above the retries wait 500, 1000 and 2000 ms. |

- The operation succeeds as soon as one attempt succeeds. Only when all attempts failed does it fail, with the last error, and follow `onFail`.
- Variables are resolved once, before the first attempt.
- A timeout or cancellation stops waiting for the function even if it ignores its context; such a function keeps running in the background and its result is discarded.
- Every retry is logged as an `info` entry. The operation's own log entry has `attempts` when it was retried.

### Async operations

An `async` operation runs in the background while the workflow continues immediately with its `onSuccess`. Its result is stored when it finishes, and its outcome is logged then too. `Run()` waits for all async operations before it returns. A failing async operation is logged and counted, but does not fail the run.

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
- **A variable inside a longer string is inserted as text:** `"Hello ${store.user.name}!"`. Objects and arrays are inserted as JSON (`{"a":1}`, `[1,2]`), missing and `null` values as an empty string.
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
| `jsonEncode`, `jsonDecode` | Convert between a value and its JSON string. `jsonDecode` accepts any JSON value. |

A backslash escapes the next character in filter arguments, so they can contain `:`, `|`, `}` and leading or trailing spaces: `replace:\::-` replaces `:` with `-`, `join:\ ` joins with a space, `join:\|` with a pipe. Inside a JSON string the backslash itself is written as `\\`:

```json
"value": "${store.time | replace:\\::-}"
```

## Store and secrets

- An operation's result is written to the store under the key given by its `store` field. Without `store`, the result is discarded.
- `store` paths with dots write into nested objects: `"store": "user.address"` sets `store.user.address`.
- Later operations read results with `${store.<key>}`.
- `secrets` are read the same way (`${secrets.<key>}`) but never appear in the output.
- An operation's `secret` field writes its result into the secrets instead, e.g. a token or cookie from a login request: `"secret": "login.cookie"`. Values of any kind are masked in the logs, also inside objects and arrays.
- Secrets that are not confidential can be listed in `coda.plaintextSecrets` by path, e.g. `["region", "coda.region"]`: they and everything under them are not masked. A plaintext secret loaded by `secret.get` is added to it; a confidential value written over a plaintext one removes it again.
- To keep secrets beyond the run, use the [secret functions](#secrets).

## Output: logs and stats

`Marshal()` returns the store, plus logs and stats if enabled in `coda`:

| Setting | Adds |
|---|---|
| `logs` | A log entry for the run and for every executed operation, see [Log entries](#log-entries). |
| `stats` | Counters and runtimes. |
| `extended` | The `coda` settings and the `operations` themselves. |

`logLevel` (`debug`, `info`, `warn` or `error`, default `info`) is the least important level of the log entries written. `debug` adds an entry when an operation starts and the details functions log, such as the requests they send.

`Marshal()` answers in the format of the input: JSON for `FromJson`, YAML for `FromYaml`.

### Log entries

```json
{"type": "info", "level": "info", "time": "2026-12-04T19:58:13.102136+01:00", "message": "found 5 operations"}
{"type": "start", "level": "debug", "time": "…", "message": "operation 'greet' (thirdparty: greet) started",
 "operation": "greet", "action": "thirdparty.call", "name": "thirdparty: greet", "execution": 1}
{"type": "function", "level": "info", "time": "…", "message": "looking up the greeting",
 "operation": "greet", "action": "thirdparty.call", "name": "thirdparty: greet", "execution": 1}
{"type": "operation", "level": "info", "time": "…", "message": "operation 'greet' (thirdparty: greet) succeeded after 33.2ms",
 "operation": "greet", "action": "thirdparty.call", "name": "thirdparty: greet", "execution": 1, "duration_ms": 33.201}
{"type": "operation", "level": "error", "time": "…", "message": "operation 'slow' #2 (thirdparty: sleep) failed after 502.4ms",
 "outcome": "failure", "error": "third-party bash (fn \"sleep\") timed out after 500ms: …",
 "operation": "slow", "action": "thirdparty.call", "name": "thirdparty: sleep", "execution": 2, "duration_ms": 502.41}
```

| Field | Description |
|---|---|
| `type` | `info` for messages about the run (and retries), `start` when an operation starts (level `debug`), `function` for what its function logs while it executes, `operation` for its outcome. |
| `level` | `debug`, `info`, `warn` (e.g. a retry) or `error` (a failed operation). |
| `time`, `message` | When and what. |
| `outcome`, `error` | Only on failure: `outcome` is `failure` and `error` says why. **No `outcome` means success.** |
| `operation`, `action`, `name` | The operation's id, its function and a readable name. Set on all entries of an operation. |
| `execution` | Counts the executions of the operation in the run, from 1: in a loop, the entries of each pass have their own number, and messages name it from the second on (`'slow' #2`). |
| `duration_ms` | Runtime of the operation. |
| `async` | Set for async operations. |
| `attempts` | Set when the operation was retried: the number of times its function was called. |

Functions log what they do: `http.request` and `http.multipart` each request (`debug`; the URL without query) and its response (status, duration and size), `os.exec` the command and its stderr line by line (`debug`), `thirdparty.call` what the program writes to stderr (`info`), line by line as it writes it. At most 1000 lines of 4096 bytes are kept per call. The values of `secrets` are replaced with `***` in all entries, except the plaintext ones (`coda.plaintextSecrets`).

To get the entries while the workflow runs, e.g. to stream them to a server, register a function with `OnLog` before `Run`. It gets every entry as it is written, those written so far first: an operation's entry when the operation ends. Entries come in the order of the logs and one at a time, but from the goroutines of the run, and no other entry can be written meanwhile, so hand them over (e.g. to a channel) instead of sending them from the function:

```go
c, _ := coda.New().FromJson(workflow)
entries := make(chan coda.LogEntry, 1000)
c.OnLog(func(e coda.LogEntry) { entries <- e })
```

### Stats

`coda_runtime_total_ms`, `operations_runtime_total_ms`, `operations_total`, `operations_successful_total`, `operations_failed_total`, `operations_blacklisted_total`, `operations_retried_total`, `variables_total`, `variables_successful_total`, `variables_failed_total`.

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

### Image

| Action | Description | Parameters |
|---|---|---|
| `image.resize` | Resize an image | `source` or `value`, `width` (integer), `height` (integer), `mode` (`fit` `fill` `stretch`), `filter` (`lanczos` `catmullrom` `linear` `box` `nearest`), `destination`, `format` (`jpeg` `png` `gif` `tiff` `bmp`), `quality` (integer) |

The input is read from a file (`source`) or a string (`value`): a data URL (`data:image/png;base64,…`) or plain base64. JPEG, PNG, GIF, TIFF, BMP and WebP can be read; JPEGs are rotated according to their EXIF orientation. Images over 100 megapixels are rejected.

Give `width`, `height` or both. With only one, the other follows the aspect ratio. With both, `mode` decides: `fit` (default) scales to fit inside the box keeping the aspect ratio, `fill` covers the box and crops the overflow from the center, `stretch` ignores the aspect ratio.

The result is written to `destination` if set, otherwise returned as a data URL, which `http.multipart` and `ai.openai` accept directly. The output `format` defaults to the destination's extension, else the input's format; `quality` (1–100, default `90`) applies to JPEG. Returns `width`, `height`, `format` and either `path` (absolute) or `data`:

```json
"thumbnail": {
  "action": "image.resize",
  "params": { "source": "photo.jpg", "width": 256, "height": 256, "mode": "fill", "format": "png" },
  "store": "thumb"
}
```

`${store.thumb.data}` is then the PNG as a data URL.

### HTTP

| Action | Description | Parameters |
|---|---|---|
| `http.request` | HTTP request | `url`*, `method`* (`GET` `POST` `PUT` `PATCH` `DELETE`), `headers` (object), `body` (any), `timeout` (integer, ms, default `60000`), `insecure` (boolean, accept invalid TLS certificates) |
| `http.multipart` | multipart/form-data request; string values are fields, data URLs (`data:…;base64,…`) are files | `url`*, `method`* (`POST` `PUT` `PATCH`), `headers` (object), `body`* (object), `timeout` (integer, ms, default `60000`), `insecure` (boolean, accept invalid TLS certificates) |

Both return `status`, `headers` and `body`. Bodies with a JSON content type (`application/json`, with or without a charset, or `…+json`) are decoded. Binary bodies (not valid UTF-8, e.g. images) are returned as data URLs (`data:image/jpeg;base64,…`), so they can be passed to `image.resize`, `http.multipart` or `ai.openai` unchanged; other bodies are strings. A status of 400 or higher fails the operation.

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
| `os.exec` | Run a command; returns `stdout`, `stderr` and `code`. A non-zero exit code fails the operation with the command's output. | `command`*, `arguments`* (array) |
| `os.env.get` | Read an environment variable | `value`* |
| `os.name` / `os.arch` | Operating system / architecture | — |
| `io.stdout` / `io.stderr` | Write a string | `value`* |

### Secrets

Values kept beyond the run, e.g. a session cookie that one run logs in for and later runs reuse, also runs of other workflows. Where they are kept is up to the program running the workflow: it provides a `fn.SecretStore` with `SetSecretStore` (see [Go API](#go-api)); without one these functions fail. Values are any JSON but null: strings, numbers, booleans, objects and arrays.

| Action | Description | Parameters |
|---|---|---|
| `secret.set` | Keep a value under a key, replacing the value and options it had. Fails for a locked secret | `key`*, `value`* (any), `ttl` (integer, seconds until it expires; default: as the store decides), `plaintext` (boolean: people may see it again and it is not masked in the logs; default `false`: encrypted, never revealed, masked), `locked` (boolean: runs can no longer change or delete it) |
| `secret.get` | Load a value. Fails if there is none (or it expired), unless `default` is given | `key`*, `default` (any) |
| `secret.delete` | Remove a value; returns whether it existed. Fails for a locked secret | `key`* |

Load values with the operation's `secret` field, not `store`: so they stay out of the output and, unless they are plaintext, are masked in the logs.

```json
{
  "operations": {
    "load":  { "entrypoint": true, "action": "secret.get", "params": { "key": "session" }, "secret": "session", "onSuccess": "call", "onFail": "login" },
    "login": { "action": "http.request", "params": { "url": "https://api.example/login", "method": "POST" }, "secret": "login", "onSuccess": "save" },
    "save":  { "action": "secret.set", "params": { "key": "session", "value": { "cookie": "${secrets.login.headers.Set-Cookie.0}" }, "ttl": 3600 }, "onSuccess": "load" },
    "call":  { "action": "http.request", "params": { "url": "https://api.example/data", "headers": { "Cookie": "${secrets.session.cookie}" } }, "store": "data" }
  }
}
```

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
3. Write logs to **stderr**: every line becomes a log entry of the operation as it is written (at most 1000 lines per call).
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

`FromYaml` validates YAML workflows against the same schema. `Schema()` returns the schema, e.g. for editor autocompletion or a workflow builder.

## Go API

| | |
|---|---|
| `coda.New()` | Create an engine instance. Use one instance per run. |
| `coda.Register(name, *fn.FnEntry)` | Add a custom function, see [Custom functions](#custom-functions). |
| `(*Coda).FromJson(string)` / `FromYaml(string)` | Load and validate a workflow. |
| `(*Coda).Run()` | Execute the workflow. Returns an error if an operation failed without `onFail`. Returns once async operations have finished too. |
| `(*Coda).RunContext(ctx)` | `Run` with a context: canceling it stops the run. |
| `(*Coda).OnLog(func(LogEntry))` | Get every log entry as it is written, e.g. to stream the logs of a running workflow, see [Log entries](#log-entries). |
| `(*Coda).Marshal()` | The result: store, plus logs and stats if enabled. |
| `(*Coda).ToDto()` | The same result as a Go value. |
| `(*Coda).SetSecretStore(fn.SecretStore)` | Where the [secret functions](#secrets) keep their values: implement `Get` (returning the value with its `fn.SecretOptions`), `Set` (with `fn.SecretOptions`: a ttl, 0 for the store's default, whether it is plaintext and whether it is locked) and `Delete`; `Set` and `Delete` return `fn.ErrSecretLocked` for locked secrets, e.g. backed by a server. `fn.NewMemorySecretStore()` keeps them in memory. |
| `(*Coda).Blacklist(fn.FnCategory)` | Disable a category of functions for this run, e.g. `fn.FnCategoryOS`. Operations of that category fail. |
| `(*Coda).Schema()` | The JSON schema for workflows. |

Categories: `File`, `Image`, `String`, `Time`, `I/O`, `Messaging`, `OS`, `HTTP`, `Hash`, `Math`, `AI`, `Utils`, `Secrets`, `Third Party`.

### Custom functions

Programs embedding Coda can add their own functions with `coda.Register`. Register them at program start, before loading workflows: the schema is regenerated to include them, so their parameters are validated like those of the built-in functions. The registry is shared by all `Coda` instances, and names must be unique.

```go
err := coda.Register("crm.findCustomer", &fn.FnEntry{
	Name:        "Find Customer",
	Description: "Looks up a customer by id",
	Category:    fn.FnCategoryUtils,
	Parameters: []fn.FnParameter{
		{Name: "id", Description: "The customer id", Mandatory: true},
		{Name: "withOrders", Description: "Include the orders", Type: "boolean"},
	},
	Handler: func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var p struct {
			ID         string `json:"id"`
			WithOrders bool   `json:"withOrders"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		customer, err := crm.Find(ctx, p.ID, p.WithOrders)
		if err != nil {
			return nil, err // fails the operation: onFail is followed
		}
		return json.Marshal(customer) // stored under the operation's "store" key
	},
})
```

| `FnEntry` field | Description |
|---|---|
| `Handler` | `func(ctx, params) (result, error)`. `params` has all variables resolved. `ctx` is canceled on timeout or when the run is canceled: watch it in long-running work. |
| `EnvHandler` | Instead of `Handler`, for functions that need the run's data: `func(ctx, env, params)`, where `env.Store` and `env.Secrets` are read-only snapshots. Set exactly one of the two. |
| `Name`, `Description` | Human-readable name and description, e.g. for a workflow builder. |
| `Category` | The category, used by `Blacklist`. |
| `Parameters` | The accepted keys of `params`: `Name`, `Description`, `Mandatory`, `Type` and `Enum`. `Type` is a JSON schema type (`string`, `number`, `integer`, `boolean`, `array`, `object`), several of them separated by commas, or `any`; empty means `string`. Strings are always accepted too, so every parameter can take a variable. |
| `LogName` | Optional: names a specific call in the logs, based on its params. |

A function writes to the logs of the run with `fn.Log(ctx, fn.LogInfo, "…")` (or `fn.Logf`), attributed to its operation; `fn.NewLineWriter` turns the output of a program into entries line by line. Without a run (e.g. in tests) nothing is logged.

`Register` returns an error for an empty or taken name, or when not exactly one of `Handler` and `EnvHandler` is set.

## Development

```bash
make test    # go test -race -v ./...
make lint    # go vet and staticcheck
make fuzz    # run every fuzz target, FUZZTIME=30s each by default
```

CI runs the tests on Linux and macOS, `gofmt`, `go vet`, staticcheck and a short fuzzing run for every push and pull request.

The third-party tests need `bash` and [`jq`](https://jqlang.github.io/jq/); they are skipped if `jq` is missing.
