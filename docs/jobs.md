# Jobs

`homelab-daemon` keeps a durable record of long-running operations in SQLite. The CLI, dashboard, and daemon HTTP API read the same job IDs and states. Feature records such as `backup_runs`, `stack_updates`, and host update deploy records remain the source of detailed feature logs and artifacts, and each job links to them.

## API endpoints

All read and stream endpoints are on the daemon API (`/run/homelab-daemon/daemon.sock` and the signed-in dashboard socket). They are not exposed on the stack API listener.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/api/jobs` | List jobs newest first with `counts` (`running`, `queued`, `unread_failed`) and `has_more`. |
| `GET` | `/api/jobs/{id}` | Inspect one job, its items, retry links, feature record link, and safe log link. |
| `GET` | `/api/jobs/stream` | Server-Sent Events stream with an initial `snapshot` event, then `job` and `ping` events. |
| `GET` | `/api/jobs/{id}/stream` | Server-Sent Events stream of `job` updates until the job reaches a terminal state. |
| `POST` | `/api/jobs/{id}/cancel` | Cancel a queued job, or a running job when its feature allows safe cancellation. |
| `POST` | `/api/jobs/{id}/retry` | Retry a finished job as a new linked attempt after rechecking authorization and prerequisites. |
| `POST` | `/api/jobs/{id}/close-problem` | Close the open problem a failed job is part of. |

`POST /api/jobs/{id}/cancel` and `POST /api/jobs/{id}/retry` enforce the same authorization scope and checks as the underlying action. Stack callers on the stack API listener need the `control` API grant and are refused (`403`) for actions reserved for the user.

`GET /api/jobs` accepts these query parameters:

- `filter`: `all` (default), `active` (`queued` and `running`), or `failed` (`failed`, `partially_completed`, `rolled_back`, `interrupted`, `unknown`).
- `state`: one exact state code.
- `feature`: owning feature domain (`stacks`, `drafts`, `backups`, `restore`, `updates`, `storage`, `audit`, `system`).
- `before`: return only jobs with an ID lower than this integer (keyset pagination).
- `limit`: 1 to 200 (default 50).

## States

Each job stores a structured state code so clients render consistent labels:

| Code | Display label | Category | Retention |
| --- | --- | --- | --- |
| `queued` | Queued | Active | Protected |
| `running` | Running | Active | Protected |
| `completed` | Completed | Terminal | 30 days |
| `canceled` | Canceled | Terminal | 30 days |
| `partially_completed` | Partially completed | Failure | 90 days |
| `rolled_back` | Rolled back | Failure | 90 days |
| `failed` | Failed | Failure | 90 days |
| `interrupted` | Interrupted | Failure | 90 days |
| `unknown` | Unknown | Failure | 90 days |

Active jobs are never removed by history pruning. Any job whose `problem_key` matches an open problem in `notification_problems` is also kept until that problem resolves.

## Closing a problem

A failed job opens a problem, which stays open until a later success or a check resolves it. The user can also close it, from the job's details or with `homelab jobs close-problem <id>`.

Closing removes the problem from the open list and every count, without sending a notification. Nothing is retried or changed. The failed attempts of that problem stay in history for another 90 days, are marked read and carry `problem_closed_at`. A later failure opens a new problem, and so does a check that still finds the condition. There is no reopening a closed problem.

## CLI and machine-readable output

```sh
homelab jobs [--active | --failed] [--state <state>] [--feature <feature>] [--before <id>] [--limit <n>]
homelab jobs list [--active | --failed] [--state <state>] [--feature <feature>] [--before <id>] [--limit <n>]
homelab jobs show <id>
homelab jobs follow <id>
homelab jobs cancel <id>
homelab jobs retry <id> [--follow]
homelab jobs close-problem <id>
```

Put `--json` before `jobs` for machine-readable JSON on stdout. Prompts and error objects go to stderr.

- `homelab --json jobs list` prints a `JobListResponse` object: `jobs`, `counts`, and `has_more`.
- `homelab --json jobs show <id>` prints one `Job` object.
- `homelab --json jobs follow <id>` prints the finished `Job` object when the job ends.
- `homelab --json jobs cancel <id>` prints the updated `Job` object.
- `homelab --json jobs close-problem <id>` prints the updated `Job` object.
- `homelab --json jobs retry <id>` prints the new queued `Job` object (or the finished `Job` with `--follow`).

`homelab jobs follow <id>` reconnects if the daemon restarts and exits `0` for `completed` or `1` for any other terminal state. Stopping it ends only the watch.

## Queue, contention, and restart recovery

Conflicting jobs share a resource lock and run in request order (FIFO) with no manual priority or reorder controls. Independent jobs hold disjoint locks and run in parallel. Waiting jobs report their wait code, explanation, and blocking job ID.

Before starting a queued job, the daemon rechecks permissions, targets, approvals, and prerequisites. After a daemon restart or host reboot, the daemon reconciles every running attempt with its owning feature before dispatching waiting work. Surviving external work can be adopted without duplicate dispatch. Interrupted writes are recorded as `interrupted` and never replayed automatically.

Measured progress appears in `progress` (`kind`, `current`, optional `total`). Clients display a percentage only when `total` is present and greater than zero.

## Privacy and safety

Jobs records only host-known initiators: `operator` (shown as User in the dashboard and CLI), a named `stack`, `schedule`, or `system`. Credentials, tokens, URL passwords, private keys, and raw request bodies are rejected from job payloads and redacted from error and wait text before storage.
