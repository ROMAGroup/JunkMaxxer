# JunkMaxxer in OpenFang (example integration)

OpenFang is one example MCP host. JunkMaxxer does not contain OpenFang-specific or OS-specific code; it exposes a portable stdio MCP server (`jm mcp`) that any MCP-capable host can run.

## Two roles, two config entries

| Entry | Role | Tools | Who uses it |
|---|---|---|---|
| `junkmaxxer` | `agent` | `jm_directive`, `jm_env`, `jm_cache`, `jm_context`, `jm_status`, `jm_size`, `jm_plan`, `jm_work_new`, `jm_queue_*`, `jm_msg_*` | Agents doing work/planning/coordination |
| `junkmaxxer-operator` | `operator` | agent tools plus `jm_prepare`, `jm_grade`, `jm_verify`, `jm_run`, `jm_clean` | Harness/operator only, never an untrusted agent |

Never put the operator entry in an agent's OpenFang config. Grading feedback is an oracle on hidden tests, and operator cleanup/run tools can mutate state. An agent that can grade or run operator tools can learn hidden answers or cause unsafe actions.

## Setup

1. Build `jm` for the machine that runs OpenFang:
   ```
   go build -o bin/jm ./cmd/jm            # or on Windows: bin\jm.exe
   ```
   Or cross-compile with `go run ./tools/dist`.
2. Copy `openfang.toml.example` into the OpenFang config and replace the path in `command` with the absolute path to `jm`. OpenFang rejects `..` in the command path.
3. Start OpenFang. The `jm` tools show up for agents.

## Why the env list matters

OpenFang runs stdio MCP servers with `env_clear()`. It passes through only the variables listed in `env` (plus `PATH`). Without them:

- `JM_HOME` is missing, so the grading home falls back to the default. The `jm_size` overlap check then runs against the wrong directory.
- `LOCALAPPDATA` / `XDG_DATA_HOME` / `HOME` may be missing, so the default home can't be resolved.

The example config lists them. `JM_HOME` should contain `policy.json` (required for `jm_status`/`jm_plan`/`jm_run`/`jm_clean`) and should be outside agent work areas. Set `JM_WORK` to a JunkMaxxer-owned work root outside `JM_HOME`.

## Verifying the connection

With OpenFang running, ask an agent to call `jm_context` (or `jm_status`). It should report JunkMaxxer context/policy/device guidance and budgets, and it should not expose hidden grading internals. Ask it to call `jm_grade` or `jm_run`; it should get no such tool in agent role. Those are the boundaries that matter.

## Not verified here

I haven't run OpenFang itself. I verified the MCP protocol behavior of `jm mcp` directly over stdio, with the same message sequence OpenFang sends, and I tested the role separation in unit tests. The OpenFang config snippet follows its documented `[[mcp_servers]]` format. I couldn't confirm the rest of the OpenFang setup (install, daemon, dashboard) from this machine, because installing OpenFang is a system change I haven't made.
