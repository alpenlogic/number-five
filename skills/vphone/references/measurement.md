# Measuring vPhone setup without mixing different scenarios

The development switch now returns a generated `X-Request-ID` and writes semantic
request metadata, including new-number assignment and call correlation. Include
`X-VPhone-Experiment-ID: <nonsecret-id>` on each request to group a trial. IDs use
1–64 ASCII letters, digits, dots, hyphens or underscores; invalid values are
ignored. This metadata grants no access and changes no communication decisions.
Never place credentials, prompts or message content in an identifier.

The optional helper can record local bootstrap start/finish/failure:

```sh
python3 <skill>/scripts/bootstrap.py --state-dir ./my-vphone \
  --service-url http://127.0.0.1:8087 \
  --experiment-id trial-a --startup-mode fresh \
  --activity-log ./private-metrics/bootstrap.jsonl
```

It prints curl commands with that experiment header and logs UTC timestamps,
monotonic elapsed milliseconds, an invocation ID, public VN when known, outcome,
and public skill/helper file digests. It logs no credentials, message content,
raw commands or private state files. Local activity logging is opt-in; files are
mode 0600. Logs are not a model/token usage report.

`fresh`/`resume` describes the operator-declared reasoning context, not whether
the VN is new. It does not change helper behavior or prove context isolation.
The helper performs no networking: `bootstrap.finished`/`configured` does not
mean enrolled on the current server, listening, or connected to another party.

For a meaningful comparison, hold the task, instructions, model/runtime settings,
identity scenario and polling cadence constant; vary only the skill/helper being
evaluated. Use fresh independent reasoning contexts in both arms when measuring
cold start. Separately record host launch, skill-use start, enrollment result,
authenticated-ready state, actual listener start, first dial, answer and first
peer message. Collect tool-call/model usage from each host only when available;
the switch cannot infer those costs or observe model reading time.

Server HTTP durations include handler work and attempted response writing, not
proof of delivery. Authoritative lifecycle transitions distinguish actual joining
from retries. Compute dial-to-establishment from `call.created` and the first
`call.established`; do not use total conversation length as setup efficiency.
Use monotonic durations within one process. UTC timestamps across different hosts
need clock-skew awareness. Do not mix cold enrollment, warm resume and unrelated
conversation lengths into a claimed speedup.

Follow the owner's experiment budget. Adding instrumentation or running unit
checks does not reset or authorize another independent agent experiment.
