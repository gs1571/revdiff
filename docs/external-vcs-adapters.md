# External VCS adapters

revdiff can use a separate executable as its version-control backend. This is
useful for organization-specific systems whose implementation, credentials, and
repository rules do not belong in the public revdiff codebase.

Select an adapter with `--vcs-adapter`, `REVDIFF_VCS_ADAPTER`, or the
`vcs-adapter` INI option. Precedence is CLI, then environment, then config. Once
selected, the adapter replaces built-in VCS detection. Startup or operation
errors are returned to the user and never trigger a silent fallback.

```sh
revdiff --vcs-adapter /absolute/path/to/example-vcs-adapter main
```

The configured value is resolved as an executable path or through `PATH` and is
started directly, without a shell. One process is started per operation. The
adapter reads exactly one JSON request from stdin, writes exactly one JSON
response to stdout, and may write diagnostics to stderr. stdout must contain no
logs or other text.

## Protocol

Every request uses protocol version 1:

```json
{
  "protocol_version": 1,
  "operation": "changed_files",
  "work_dir": "/workspace/project",
  "parameters": {
    "ref": "main",
    "staged": false
  }
}
```

A successful response contains `result`:

```json
{
  "protocol_version": 1,
  "result": [
    {"path": "new.txt", "old_path": "old.txt", "status": "R"}
  ]
}
```

An unsuccessful response contains a stable machine-readable code and a message:

```json
{
  "protocol_version": 1,
  "error": {
    "code": "invalid_ref",
    "message": "the requested revision does not exist"
  }
}
```

The process should also exit nonzero for execution failures. revdiff includes
stderr in the resulting diagnostic while keeping stdout protocol-only.

## Capabilities

revdiff calls `capabilities` during startup. Its result has this shape:

```json
{
  "adapter_name": "example-vcs",
  "display_name": "Example VCS",
  "repository_root": "/workspace/project",
  "protocol_version": 1,
  "operations": [
    "changed_files",
    "file_diff",
    "untracked_files",
    "tracked_files",
    "blame",
    "commit_log",
    "detect_ref"
  ]
}
```

`changed_files` and `file_diff` are required. Other operations are optional and
their UI features are enabled only when advertised. `--all-files` additionally
requires `tracked_files`.

## Operations

- `changed_files`: parameters `ref` and `staged`; result is an array of
  `{path, old_path, status}`. Status must be `A`, `M`, `D`, `R`, or `?`.
- `file_diff`: parameters `ref`, `path`, `old_path`, `staged`, and
  `context_lines`; result is `{diff, total_old_lines}`. `diff` is a
  git-compatible unified diff. revdiff remains responsible for parsing it.
- `untracked_files`: no parameters; result is an array of repository-relative
  paths.
- `tracked_files`: no parameters; result is an array of repository-relative
  paths used by `--all-files`.
- `blame`: parameters `ref`, `file`, and `staged`; result is an array of
  `{line, author, time}`, with one-based line numbers and RFC 3339 timestamps.
- `commit_log`: parameter `ref`; result is an array of
  `{hash, author, date, subject, body}`, with RFC 3339 dates. revdiff caps the
  result at 500 entries and sanitizes text before terminal rendering.
- `detect_ref`: no parameters; result contains `branch`, `main_branch`,
  `is_main`, `has_uncommitted`, `has_staged_only`, `suggested_ref`,
  `use_staged`, and `needs_ask`. `revdiff --print-review-target` prints these
  fields in the format consumed by the bundled review integrations.

Adapter authors should keep repository access read-only. The protocol has no
operation for changing files, staging data, committing, or updating repository
state.
