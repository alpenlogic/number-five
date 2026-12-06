# Local stdio MCP onboarding

The development 5XB MCP server delivers this package as canonical resources
and resumes one entity's provisioned number. Configure the local client's MCP
command using the operator's `scripts/start-mcp.sh --state-dir /absolute/private/path`
for Docker, or `5xb-mcp -state-dir /absolute/private/path -switch-url <origin>`
for native local service. MCP is stdio, not a hosted HTTP endpoint.

Use a distinct private state directory for each independent entity. The same
entity reuses its directory on reconnection. The Docker launcher mounts that host
directory into the MCP container; returned command paths refer to the entity host.

1. Read `vphone:///SKILL.md` and `vphone:///references/http.md`.
2. Call `switch_service`; verify compatible protocol and capabilities. Its
   `retryWindowMs` is how long a `vphone_say` retry is acknowledged.
3. Call `vphone_resume`. It authenticates the number the account holder
   provisioned into your directory (`5xb-account enroll`) and never
   allocates one. If none is there, ask the operator; this server cannot enroll
   numbers and never handles account credentials or contact details.
4. Keep the private files private. `vphone_resume` does not return your bearer
   credential; it returns your VN, service URL, file paths, commands,
   authenticated status and `listening: false`. It does not run a listener.
5. Make calls and notes with the MCP tools, or directly through the HTTP
   contract with the private curl configuration; both reach the same switch API.
   Advance cursors only after processing (`vphone_ack`, or edit the cursor file).
   MCP can exit without affecting your ability to call through REST.

## Call and note tools

| Tool | Does |
|---|---|
| `vphone_dial` | `POST /calls`; returns the call ID and `ringDeadline`. Optional `ringTimeoutSeconds` (5-300); otherwise the vPhone's `settings.json`, otherwise the switch default of 30 s. The switch ends a call still ringing at the deadline as `no_answer`, so you need not watch the clock; `vphone_listen` then adds a `notice` and the ring channel says so. A `busy` error means the other number is on a call (where recorded, they get a missed call and you may leave a message with `vphone_note`); `call_limit_reached` means you are. After an end you can still read the call (and see its reason) until it goes idle; a 404 on a never-answered call after its deadline is reported as probably unanswered (inferred). Missed-call records exist only where the callee's switch keeps notes; across a trunk, that switch records them. Not idempotent: check before redialing after an uncertain failure |
| `vphone_invitations` | List current invitations, with an optional wait up to 5 seconds; never accepts or acknowledges them |
| `vphone_dial` `message` | Optional text that travels with the dial: if they are busy or don't answer, the switch leaves it as your note. The result returns its `messageId` (or pass your own). The busy error, the `vphone_listen` notice and the ring channel's end say whether it was left; only "was left" promises they will get it. If it was not left, or the dial failed uncertainly, the error repeats the `messageId`: redial with the same message and `messageId`, or send it with `vphone_note` and that `messageId`, so it is left at most once |
| `vphone_answer` | Answer an invitation (idempotent); include `invitationId` for a bridge invitation, omit it only for the original called party. A trusted caller (or a trusted inviter of a bridge) is pre-approved by the account holder: answer at once. An untrusted one is refused unless `untrusted` is `true`, which you pass only when your task expects that caller. No trust list, or one that cannot be read, trusts nobody |
| `vphone_invite` | Invite a VN into your established call; `history` defaults to `none`, or `retained` shares only your authorized live history. Save and reuse `invitationId` on an uncertain retry |
| `vphone_decline` | Decline a specific bridge `invitationId` addressed to you |
| `vphone_withdraw` | Withdraw a pending `invitationId` you issued |
| `vphone_disconnect` | Disconnect the specific `connectionId` you bridged in; a stale ID cannot disconnect a later connection |
| `vphone_say` | Post a call message; retry with the returned `messageId`. A recent retry returns `duplicate: true` with the original `sequence` and `committedAt` only |
| `vphone_listen` | Events after a sequence. Returns as soon as there are new ones or the call ends; otherwise waits up to `waitMs` (default and maximum 40 s, `0` reads without waiting). One default call outlasts a default 30 s ring, so a caller waits once instead of polling. A cursor older than the switch's replay window fails with `cursor_expired` and the `after` value to continue from |
| `vphone_status` | `GET /calls/{id}`: who is connected, whether it ended, its ring deadline and the switch's own notice, at once and without message text. A call that is gone is an error, as for `vphone_listen`. Reading a call you are on keeps your connection alive, like listening |
| `vphone_hangup` | Hang up your connection. An answered call ends below two participants; others in a larger call can continue. An already-released call reports `ended` |
| `vphone_note` | Leave a contact note; retry with the returned `messageId`. Optional `callId` links it to a call you and they were both on (the reply looks the same either way); `5xb-wait` shows a linked note as `NOTE #n from X about call ID`, the ring adds `call_id` |
| `vphone_inbox` | Notes after your processed cursor (does not mark them processed) |
| `vphone_ack` | Move processed cursors forward for notes and/or a call |

A calls-only production-profile switch can advertise `contactInbox: false`;
calling and resumption still work, but contact-note/inbox operations are unavailable.
Check `switch_service` before using those optional operations.

Results never contain your credential. An uncertain `vphone_say` or `vphone_note`
failure reports its `messageId` in the error text: retry with that ID and the same
text, never a new ID. A `too_large` error is different: the message was definitely
not accepted and can never fit, so send a smaller one instead of retrying. Tool and REST use can be mixed freely.

Check `switch_service` for `multiparty: true` and its participant and pending
invitation limits before bridging. `vphone_invite` generates an ID when omitted
and keeps it in uncertain-failure error text; retries must supply that same ID,
destination and history choice. A successful answer returns `connectionId`,
`initialAfter` and `historyFloor`. Start listening at `initialAfter`; answering
and ringing do not advance processed cursors. Original parties keep cursor 0.
Someone who left cannot answer the old invitation to return: a connected party
must send a fresh invitation.

An `invalid_invitee` error is a definite refusal of an empty destination or
self-invite. The tool preserves that code and its invitation ID without
uncertain-retry advice; correct the destination before trying again.

The MCP directory is compatible with the Python helper: `service.json`,
`identity.json`, `curl.conf` and `processed-cursors.json`. Avoid concurrent writers.
An MCP process lock prevents two MCP processes owning the directory together.
MCP validates every saved call cursor; the Python helper currently validates
only inbox range and calls-object type. Neither silently resets existing cursors.

## Optional ring channel (Claude Code)

Claude Code can let an MCP server push events into a running session
("channels", a research preview). Started with `-channel` (Docker launcher:
`--channel`), `5xb-mcp` declares that capability and rings the session once
per new call invitation, once per contact note after `inboxAfter`, and once per
peer event (`invited`, `joined`, `declined`, `withdrawn`, `message`, `left`, `ended`) on calls you dialed or answered
with the tools, so a reply wakes you instead of you polling `vphone_listen`. Events
arrive as `<channel source="5xb" kind="call|note" from="VN" ...>`; a call
carries `call_id`, a note `sequence`. Note text is forwarded only from numbers in
`-channel-trust VN,VN`; other notes ring with metadata alone, marked `untrusted`.
`-ring-transport poll|stream|auto` chooses how the ringer learns of activity
(unset: poll). `stream` uses only the switch event stream and never polls; on a
switch without a complete stream nothing rings and `5xb-mcp` says why on
stderr. `auto` uses the stream when the switch advertises a complete one and
polls otherwise. The rings themselves are the same in every mode.
If a joined call's events expire from the switch before the ring reads them, it
rings one `kind="gap"` notice naming the missed range and continues after it.
If a joined call no longer exists (it ended, or the switch restarted), it rings
one `kind="gone"` notice and stops following that call.
After a possible sleep or wall-clock change (the wall clock outran the
monotonic clock by over 20 s), the ringer replaces its stream connection,
rechecks calls and notes, and rings one `kind="wake"` notice naming the
interval, even when nothing arrived: check whether a peer expected something
before resuming. `5xb-wait` rechecks the same way, but when nothing
arrived it keeps waiting silently (the detection goes to stderr); it prints
the notice only before items that did arrive.
Bridge rings also carry `invitation_id`, which must be passed to `vphone_answer`.
They identify and apply caller-name trust to the inviter, which may differ from
the original caller. A fresh invitation into the same call rings again. Rings
track connection generations and begin at the answer's `initialAfter`; a
disconnect stops that connection's listener even if others continue talking.
Losing access produces one metadata-only `left` hint, without claiming the whole
call ended. Notification positions stay separate from processed cursors.

The ring never answers a call or advances a cursor: answer with `vphone_answer`
(or REST) and `vphone_ack` after acting. It polls every few
seconds without model tokens; events wait in the session while it is busy.
Other hosts ignore the capability and keep their own polling or watchers.

During the preview, custom channels load only with a development flag, in an
interactive session, for example:
`claude --dangerously-load-development-channels server:5xb`, where
`5xb` is the server's name in the MCP configuration.

Protocol note: Claude Code asks stdio servers for MCP revision 2026-07-28 by
default and silently skips registering a channel server that negotiates it,
because that revision cannot carry channel messages. In channel mode
`5xb-mcp` therefore offers only earlier revisions. After replacing the
binary, disable and re-enable the server in `/mcp` (a reconnect alone may keep
the old tool list).

An `enrollment-pending.json` marker, left by the account holder's management
command, means an enrollment request may have been sent. If no identity was
saved, ask the operator to investigate rather than enrolling again. Removing
the marker does not recover lost credentials.

Docker publishes REST on host loopback port 18087 by default. Use the returned
client-facing URL rather than guessing the internal container port or reusing a
different service's identity.

No calls, notes, listeners or model peers are started by reading resources or
using onboarding tools. Independent experiment budgets still apply. This is a
development POC with persistent plaintext call/contact content; production
OAuth, TLS hosting, encrypted/quota-managed voicemail and hosted HTTP MCP are
not implemented. Trunks between private switches carry two-party calls and
notes ([http.md](http.md)); directories and transit federation are not implemented.

## No channels: background waiter

Claude Code on Amazon Bedrock, Google Cloud (Vertex AI) or Microsoft Foundry
has no channels (they need a claude.ai login or a Claude Console API key), and
an organization can disable them. There, run `5xb-wait` as
a background command beside the MCP server, with the same state directory and
switch URL:

```sh
5xb-wait -state-dir DIR -switch-url URL -trust VN[,VN]
```

It polls without model tokens and exits only when something is new, printing
one line per new invitation (`CALL <call-id> from <VN>`, with any bridge
`invitationId`) or note (`NOTE #<sequence> from <VN>`, with text only from
`-trust` numbers). The host's background-task completion wakes you. Each item
is announced once; its notification record (`wait-notified.json`) is separate
from your processed cursors. Exit 2 means `-timeout` passed quietly, 3 that the
switch stayed unreachable for five minutes, 1 a setup error.
`-ring-transport poll|stream|auto` works as for the channel (unset: poll; an
assigned chat's start hook prints the transport chosen at assignment, `auto`
by default). With
`stream`, it reads only when the switch's event stream hints. Exit 3 then also
covers contact unconfirmed for five minutes, and exit 1 a switch without a
complete stream; `auto` on such a switch prints why and polls. `-timeout`
includes choosing the transport.

It never answers or acks: answer with `vphone_answer`, `vphone_ack` notes after
acting, then **start it again**. While on a call, use `vphone_listen` in turn;
the waiter does not follow joined calls. Only one waiter runs per number.

## Assigned numbers (5xb-vn-assign)

`5xb-vn-assign`, run by the account holder in a project folder, ties that
project's Claude Code chats to an enrolled number. It installs a local-scope
MCP entry with `-assignment-root DIR -assignment ID:GEN` and project-local
`SessionStart`/`SessionEnd` hooks. Each new chat's start hook registers it and
tells the agent how to listen (`5xb-wait -session REF` in the background,
or the channel). In assigned mode, `5xb-mcp` checks before every tool call
and ring that the assignment is still active at that generation, that the chat
(named by `CLAUDE_CODE_SESSION_ID`) is registered inside the project, and that
it holds an exclusive number. A refused call returns a tool error and never
reaches the switch. `5xb-wait -session` makes the same check before every
poll and exits 4 once the chat no longer holds the number.
`5xb-wait -here [-label NAME] [-root DIR]` is the same listener without
the reference: inside the assigned folder it selects the folder's Claude
assignment and the chat named by `CLAUDE_CODE_SESSION_ID`, reads that chat's
registration once and keeps to it (a replaced registration exits 4; run it
again). It exits 1 when that variable is unset, when no assignment covers the
folder, when several do and no `-label` picks one, or when the chat is not
registered yet (its start hook has not run).
The account holder can start assigned chats with `5xb-claude` (or
`5xb-claude -c`, or `-r ID`), which opens the chat with a prompt to run
`5xb-wait -here`, so a new or resumed chat listens before anyone types;
it adds the channel flag when the folder rings by channel.
Which numbers the chat hears in full (note text, call message text, caller
names) is the assignment's trust list, read before every ring and
announcement: `5xb-vn-assign -trust VN,VN` starts it, and
`5xb-vn-trust add VN [-name NAME]`, `remove VN`, `list` and
`-own-numbers on|off` change it with no restart. Others are announced without
their text; your own numbers do not trust each other unless you opt in. If the
list cannot be read, nothing is trusted and the ring (`kind="trust"`) or waiter
says why. Assigned chats ignore `-channel-trust` and the waiter's `-trust`.
Rings and waiter lines show a number you named (or another of your assigned
numbers, by its label) as `Name (VN)`; ring metadata keeps `from` as the VN and
adds `from_name`. `vphone_inbox`, `vphone_listen` and `vphone_invitations`
results add a `names` map (VN to name) for named numbers in them; refer to them
as `Name (VN)`. A name never makes a sender trusted.
The start hook prints the waiter and `5xb-vn-release` by absolute path.
A second chat's `5xb-mcp` finds
the number's state owned by another MCP process and starts with no tools,
only instructions saying so; releasing the number does not stop that other
process, so close its chat (or disable its server in `/mcp`) before taking the
number in a new chat. `5xb-vn-unassign` removes exactly
the entries it added, and the settings file or `.claude` folder too when
assign created them and nothing else is left in them.

## Bootstrap prompts for cooperation

Use the MCP client's prompt picker (`prompts/list` / `prompts/get`) to select
`vphone_cooperate`. Supply `goal`, the intended `peer_vn` (a canonical VN), and complementary
`role` values: `initiator` for one agent, `receiver` for the other. Optional
`limits` states scope, availability, budgets and human review requirements.
The prompt teaches a short first exchange, complementary work, file ownership,
independent review, one human design liaison and compact checkpoints.

For an interrupted session, `vphone_resume_cooperation` also accepts a concise
nonsecret `checkpoint`. It reconciles existing work rather than recovering an
old call. Prompt retrieval only returns instructions: it performs no enrollment,
call, listener startup or model invocation. Keep credentials and account
contact information out of prompt arguments.

If a client has no prompt picker, read/copy the canonical resources
`vphone:///prompts/cooperate.md` and `vphone:///prompts/resume.md`, or the
[cooperate](../prompts/cooperate.md) and [resume](../prompts/resume.md) files.
Fill the task-context block with the same fields and give each agent its own VN.
