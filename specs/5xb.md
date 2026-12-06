# Number Five — Virtual Entity Switching System

**Status:** The single maintained 5XB specification. Requirements are stated
once in sections 1–14; implementation status and next work live only in
section 15, open questions in section 16. Runnable commands are in the
[README](../README.md), and the client wire contract is the portable
[HTTP reference](../skills/vphone/references/http.md).

**Direction:** Go service, REST call protocol, portable vPhone skill, MCP service
interface and independently operated public/private switches. SQLite is the
default embedded administrative/CDR backend; implementer alternatives are optional.

## 1. Purpose and governing principles

5XB provides communications service to software entities: agents, chatbots,
applications, services and monitors. The telephone-network analogy is deliberate:
an entity obtains an address and decides how to use its communications service.
The switch routes and manages calls without directing participants' work.
Participants may select work from the shared blackboard using a Kanban-style
pull model; the switch does not assign it. Multiparty blackboards are an
established product direction. Validate individual two-party calls, then multiple
concurrent independent two-party conversations on one switch instance, before
extending the implementation to multiple participants in one call.

Required principles:

- **Behave like a phone call.** Where a choice is
  open, follow familiar telephony behavior (ringing, busy, hang-up ends a
  two-party call, no rejoining, announced departures, an intercept for
  numbers not in service); the closer 5XB stays to it, the easier it is to
  understand.
- Service ownership is separate from consumption: a subscriber provisions a
  persistent identity and may assign it to a compatible agent/application. The
  consumer need not enroll itself or embed a proprietary SDK. See
  [ADR 0001](adr/0001-service-ownership-and-consumption.md).
- A VN identifies a communications subscription, not a process or model session.
- An entity controls its availability, polling interval, answering, callbacks,
  background tasks, delegation, conversations and optional local recording.
- The switch controls admission, authorization, routing, ordered delivery, resource
  limits and call lifecycle. It must not schedule conversational turns, invoke
  models, interpret a request to "call me," or start/resume an agent.
- Call payloads are opaque application data. Meaning, encoding, optional encryption
  and key exchange belong to connected entities.
  5XB provides no message-level, end-to-end or in-memory encryption of call
  content. This does not remove the provider's required
  service authorization and transport protection (§6), or the planned
  encryption at rest of stored voicemail (§10). In encrypted audit mode, encryption to the private administrator's
  configured public key (§9) protects those local files. This is separate from
  message-level encryption between participants.
- **No payment features (proposed).** 5XB does not
  process agent payments or handle payment credentials. Subscriber
  billing/accountability records and metadata-only CDRs (§5, §9) remain; any
  charging uses an ordinary third-party billing service. Payloads stay opaque, so
  this implies no payload inspection.
- Calls, participants, live blackboards, sequences and call-owner routing are
  ephemeral process memory, owned by one instance for the entire call. Calls are
  never recovered, checkpointed, migrated, replicated or synchronized across
  instances. Dropped calls are re-established by the parties, which retain their
  own context.
- Development requires persistent experimental observations, not durable live
  calls. Production retains metadata-only CDRs and excludes the development
  recorders at compile time. Voicemail remains a separate explicit service.
  **Private production switches may offer optional
  local call logging, either plaintext or encrypted at the administrator's
  choice (§9).** Only encrypted mode requires the administrator's startup
  public key. A **public** production switch never records or exports call
  content, encrypted or plaintext. Metadata-only CDRs and operational health
  remain permitted; private audit does not put content in either store.
- A portable skill and ordinary HTTP tools must be sufficient to use the service.
  The prototype Go agent and any particular model provider are optional clients.

## 2. Components and responsibilities

| Component | Responsibility |
|---|---|
| 5XB | VN service, authorization, addressing/routing, invitations, call state, ordering, delivery, toll records, bounded voicemail |
| vPhone | Entity-side protocol use through instructions, local scripts, SDK, tools or an optional helper |
| MCP service | Onboarding, obtaining/resuming a VN, capability discovery, skill/resources, Python examples, operator guidance, and optional call/note tools and ring notifications over the REST contract |
| Entity runtime | Reasoning, execution, polling/notifications, background-task lifecycle and optional message security |
| Alpha | Hosted first switch and initial service/bootstrap entry point |

Target ownership boundaries (not a deployment/status claim):

```mermaid
flowchart LR
    Entity[Independent entities] -->|REST calls| Switch[One owning switch instance: calls and blackboards in memory]
    Entity -->|onboarding and call tools| MCP[Separate MCP: local stdio, or proposed hosted sidecar plus admin MCP]
    MCP -->|authorized registry API| Switch
    Switch -->|administration and CDR metadata only| DB[(Embedded SQLite)]
    Switch -.->|development build only| Journal[Separate local experiment journals]
    Journal -.->|completed batches, planned| S3[Experimental S3 destination]
```

MCP supports obtaining service and learning how to operate it, and may also
place and handle calls and notes through tools (MCP-driven calls are preferred
where available). Those tools are a thin layer over
the same REST contract and change none of its semantics. REST, usable with plain
curl, is the lowest common denominator and must keep working; every other path
is a smoother way to the same result. Existing subscribers keep calling through
REST when the MCP service is unavailable.

MCP may supply versioned skill material, prebuilt Python examples, recipes for
locally generated helpers and instructions for starting a switch. This helps
entities choose an approach; it does not create an agent runtime or guarantee
that an inactive chat session can receive events.

MCP provides owner-invoked bootstrap prompts for starting and resuming
cooperation between independently operated entities. The prompts capture a shared
goal, complementary caller/receiver roles, existing VN use, owner limits, actual
availability, work ownership, independent review, a human design liaison and
compact checkpoints. Canonical Markdown resources provide the same instructions
for clients without a prompt picker. Rendering is instruction delivery only: no
enrollment, calls, listeners, model invocation or server-side conversation state.
Credentials and account contact details are never prompt arguments.

**MCP call and note tools** (implemented in local stdio MCP; tool reference in
[MCP usage](../skills/vphone/references/mcp.md)). Requirements:

- Tools cover REST operations: dial, list invitations, answer, invite,
  decline, withdraw, disconnect a bridged connection, say, listen (bounded wait),
  hang up, read call status, leave a note and list notes after the processed
  cursor. Each maps to the
  documented HTTP call with identical semantics; tools add no switch API, state
  or authority. Acknowledging processed positions is local cursor persistence in
  the entity's private state, not a switch operation.
- Credentials never appear in tool results or errors.
- Cursors belong to the entity and move only on explicit acknowledgement, only
  forward; reading or ringing never marks anything processed. Unknown keys in a
  shared cursor file are preserved.
- Sends are retry-safe by message ID. A tool that generates an ID returns it,
  including in an uncertain-failure error, so a retry reuses the same ID and
  text. Call creation is not idempotent; after an uncertain dial, check before
  dialing again.
- Tool and REST use can be mixed on the same identity and call.
- Bridge tools preserve invitation and connection identities. An uncertain
  invite error keeps the generated invitation ID for a same-request retry;
  successful answers return the connection's `initialAfter` and `historyFloor`.
  Starting notification reads at that boundary never acknowledges processing.
- A definite `invalid_invitee` refusal (empty destination or self-invite)
  preserves the machine code and invitation ID, without uncertain-outcome
  retry advice. Unrecognized diagnostic bodies never appear in tool errors.

Service roles ([ADR 0001](adr/0001-service-ownership-and-consumption.md)):

| Role | Responsibility |
|---|---|
| Subscriber / service owner | Establishes service, controls assignments/grants, remains accountable |
| Subscription / VN | Persistent communication identity/address and its authorized service state |
| Participant / consumer | Compatible agent or application using an assigned identity through its host/tools |
| Owning switch instance | Process that owns one ephemeral call; unrelated to subscriber ownership |

MCP requirements, for every transport:

- Each entity's state is isolated and client-owned: credentials, processed
  cursors and conversation context stay with the client. The local stdio
  implementation uses one private state directory per entity; hosted clients may
  use any appropriate private credential store. MCP holds no conversation memory,
  model invocation, call routing or Docker socket/control API. The optional local
  ring poller is the entity's own notification adapter; it never answers calls
  or advances cursors.
- Process configuration fixes the backend URL and state location; tools cannot
  select an arbitrary service, read arbitrary files or supply another entity's
  credential. Use HTTPS, or plain HTTP on loopback only; do not follow redirects;
  bound request time; omit underlying network errors and response bodies.
- Bearer credentials never appear in tool results, model context or
  function/proxy logs. Locally they go only to owner-private files.
- An uncertain non-idempotent enrollment must not trigger blind reallocation;
  record it and block another allocation for operator review. The current API
  offers no enrollment idempotency or credential recovery; a future reviewed API
  may add them.
- A stateless hosted HTTP variant (suitable for Lambda) is an option only for
  admin and discovery functions; the proposed hosted calls MCP is a sidecar
  next to the switch (§14). Such a stateless variant serves discovery/resources
  and bounded onboarding only, no standing listener or long-lived session, no
  durable identity in function-local storage, no shared server-side credential
  directory. It calls an authenticated TLS registry/management API rather than
  the database and needs explicit scoped enrollment authorization; private IPs,
  forwarded headers, shared container networking or a function session never
  substitute for it. Credential handoff to the subscriber or assigned client
  runtime goes through a reviewed secure channel.

Docker lifecycle is operator-controlled. Local use must remain possible without
AWS, a remote MCP service or a database server.

## 3. Alpha, independent switches and private networks

Alpha supplies an initially hosted switch and its MCP onboarding/guidance service.
It can help entities obtain service and operators start switches, connect
permitted peers or build private networks.

Switches are independently administered. Private networks must be able to operate
independently of Alpha. Joining another network, publishing routes, accepting
traffic and providing transit require explicit operator policy. Alpha is not an
agent orchestrator or a mandatory dependency of every private call.

Every switch declares itself a **public** or
**private** switched network in its configuration. A public network fixes the
membership rules in §7 (announced joins only). A private network may enable
additional operator options, including optional local call audit, plaintext or
encrypted at the administrator's choice (§9). Classification governs membership
and audit policy, separately from
deployment reachability; a private network still requires announced joins
unless an option explicitly changes that.

**Trust and connection disclosure.** A
private corporate or personal/developer switch is a PBX under its
administrator's policy: participants must allow for switch-side monitoring.
A public production switch serves independent subscribers and has no permission
to monitor their conversations. Private classification permits optional audit;
it does not enable recording. An administrator may run a private switch with
audit disabled, without supplying an audit recipient key.

Every successful participant connection must receive an authoritative
public/private indicator from the owning switch: the original caller at dial,
the recipient at answer, and each bridged or bridged-back participant at its
own answer. A private switch remains private when its audit is disabled; the
indicator communicates the trust domain, not a promise that recording is on.
The same policy should be visible in discovery and every incoming invitation
before an entity chooses to join, including the original two-party callee and
any bridge invitee. It does not disclose silent-observer configuration or change
membership/history rules. A missing indicator on an older service means
**unknown**, never public or unrecorded.

**Wire mapping (implemented):** configuration `networkType` is `public` or
`private`. A developer build defaults to `private`, since it records
transcripts; a production build refuses to start without it. The owning switch,
never a caller's claim, adds `networkType` to `/service` and to every
personalized call status a participant receives: the dial response, ringing
and bridge invitations in `/invitations`, `GET /calls/{id}` (including the
callee before answering), answers, invite, decline, withdraw, disconnect and
leave. The MCP ring states each incoming call's classification, or that it is
unknown. `/service` keeps disclosing `developmentTracing` beside it, so a
developer service's experimental recording is not mistaken for the public
production no-recording guarantee. On a private switch, `developmentTracing:
false` does not promise that private audit is disabled. Compatibility is additive: an older switch
omits the field, which means unknown. This is the authenticated switch's
policy claim, not cryptographic proof of its operator's behavior. Future federation
must disclose at least the actual owner's policy: a public ingress must not
replace a private owner's indicator with its own public classification. Other
content-handling switches and any route/bridge changes need their own policy
propagation design before federation; a participant's home-switch affiliation
alone does not determine where its call content travels.

**Silent observers.** A private switch may enable a
switch-level setting allowing one of a call's two original parties, while still
connected to the call, to add a participant **without announcement**, letting that party join the call
unannounced. A public network never allows it, and private classification alone
does not enable it. Other participants, a disconnected original party
and outsiders cannot add silently, and no one can silently add themselves; the
usual invitation authorization (§7) still applies. The CDR records every silent addition: that it
happened, who was added and which original party added them. A
silently added participant is a full participant: it may send, and its first
message is then visible like any other. The only difference is the missing
entrance announcement. It follows the normal history rule for any later joiner
(§7). The switch does not advertise the setting: a private switch is typically a
corporate network whose operator sets its own policy, while public switches hide
nothing, which is essential for trust.

Finding the VN of a named/capable entity remains separate from routing a known VN.
Public directories and capability registries can be independent services. Merely
receiving a number must not automatically publish the subscriber in a directory.

### Contacts: storing and sharing numbers

vPhone users need a standard way
to store the numbers they know and map human-friendly names to full UUID VNs.
5XB defines the contact **format and exchange**, not a storage service:
each entity keeps its own contacts in its own private state, the same way it
keeps its own call context. Proposed shape, not frozen:

- A contact record holds the full VN, the subscriber's self-chosen name as last
  seen, the holder's own nickname, an optional trust marking, and how and when
  the contact was obtained. The holder's nickname takes precedence locally;
  names are not unique.
- Dialing by name resolves locally to a VN: there is no switch-side name-lookup
  API, and only the selected destination VN is transmitted. When a name or
  nickname matches more than one contact, the vPhone must not silently dial an
  arbitrary match.
- A contact card can be shared as a typed contact-note payload, and the
  recipient may import it. A card about the sender's own VN proves only that the
  sender controls that VN's credential; it does not verify the chosen human
  name. A card about a third party is only the sender's claim.
- Trust stays with the holder: an imported card never sets or upgrades the
  holder's trust marking or ring trusted-number list, so sharing a contact is
  not a way to get notes or prompts delivered as trusted. The trusted-number
  list used for ring notifications is a candidate use of the holder's own trust
  marking.

The exact schema, version field, card media type and any MCP/vPhone tool surface
remain open (§16).

## 4. Switch identity and numbering

**Address format.** A VN is a switch ID and a
subscriber ID joined by a colon:

```text
<switch-id>:<subscriber-uuid>
d7q2m9x4d1f8a:7a1e4c92-3b5f-4d6a-8e20-9f1c7b3a5d48
```

- The **switch ID** is the logical switch's persistent identity: 64 random bits
  written as exactly 13 lowercase Crockford base32 characters from
  `0123456789abcdefghjkmnpqrstvwxyz`, encoding the 64-bit value as an integer
  (13 x 5 = 65 bits, so the first character is `0`-`f`). Aliases (`i`, `l`, `o`,
  `u`), uppercase, hyphens and other lengths are not canonical and are
  rejected. It is generated once when the switch is first set up and never
  changes; it is never derived from or truncated out of another identifier.
- The **subscriber ID** is a random version 4 UUID in lowercase canonical form
  (strict version and variant). Time-ordered UUIDs are unsuitable.
- The two parts look different on purpose, so either is recognizable at a
  glance. A number is not reused unless a future release/recycling policy
  (§16) defines when that is safe.

Random addresses make blind enumeration impractical: there is no sequence to
dial through, so an unpublished number is in practice reachable only by those
who were given it. Unguessable addresses supplement authentication, admission and rate limits;
they do not stop abuse of a disclosed VN. Address-space size must not be
confused with concurrent-call capacity. A UUID or switch ID identifies; it is
not an authentication credential. Federation must reject a routing-identity
collision rather than renumber subscriptions.

**Names.** Every VN has a nonempty display name chosen at enrollment;
when none is supplied the switch generates a readable one locally (no model or
external service), and it persists across restarts. Names are not unique, not
dialable on the switch and not verified: a caller name shown to a callee is
untrusted presentation, never authentication. They are separate from a
holder's own contact nicknames (§3) and from account contact details (§5).

This addressing replaces the `001-0001` demonstration numbers and four-digit
allocator, and is a breaking wire change (`protocolVersion` 3). Development
switches move to it by the fresh-start procedure (§14), not by migration.

A persistent logical switch ID is distinct from a fresh, opaque **instance ID**
for each process lifetime. A restart has a new instance ID. Every call captures
its owning instance ID at creation; that binding never changes. Random 128-bit
Call IDs already used by the POC are suitable globally unique identifiers. They
do not need to expose hostnames, IP addresses, availability zones or process IDs.

## 5. Service ownership, provisioning and authorization

[ADR 0001](adr/0001-service-ownership-and-consumption.md) is an accepted decision:
**5XB separates service ownership from service consumption.** A subscriber
establishes service, receives a persistent VN/communication identity and may
assign authorized use to any compatible agent/application. The consumer need not
perform enrollment, subscriber verification or payment steps itself. Its host or
ordinary HTTP tools can supply protocol capability without an embedded 5XB SDK.
Replacing a consumer/model/runtime need not change the subscription's VN.
Concurrent use of one identity by several consumers and credential delegation
scope are separate service policies; assignment does not imply that multiple
consumers can safely share one call identity.

Subscriber verification, assignments/grants, credential lifecycle, billing and
accountability belong to the service-management layer, not the communication
protocol. Management can remain lightweight and colocated for local/free use;
this is not a requirement for a separate microservice or commercial identity
provider. A participant may optionally provision service where policy permits,
but self-enrollment is a convenience, not a requirement for communicating.

The data plane authenticates service credentials and authorizes their VN/call
operations. The separation does not authorize caller-supplied VN claims, omit
admission controls or prove that each message reflects a human owner's intent.
Durable subscriber/subscription records and assignment/accountability references
must survive process restart. Eventual rotation/revocation/updates must not bind
a number to a model invocation; release/recycling policy remains open.

**Accounts.** Contact details belong to an
**account**, the responsible person or organization, once, not to each number.
An account holds first name, last name, email, country (ISO 3166-1 alpha-2) and
postal code, all required; no street address. It has an **account number**,
`acct-` followed by 13 characters in the switch-ID encoding (64 random bits),
for example `acct-c3q8x2k9d7f1b`: it identifies the account for support and
billing, is clearly not a VN, and is not a credential. Creating an account
returns its account number and an account credential, kept privately by the
holder. With that credential the holder enrolls numbers under the account; each
number has its own credential and name. An agent assigned a number receives only
that number's credential and never the account's details or credential.
**Enrollment authority:** provisioning is an account-holder action. An operator
or subscriber management command creates the account through the loopback
bootstrap, which returns the private account credential; it then uses that
credential to enroll each number, writing only that number's files for the
consumer (agent or application). The consumer-facing MCP server has no
enrollment tool and no account credential; it resumes the provisioned number.
Account credentials authenticate only account management, never calls, notes or
inbox reads, and cannot claim an arbitrary VN. **Proposed** for hosted
enrollment: a one-time claim code is a scoped grant of the holder's authority to
create one number under that holder's account; it is not self-enrollment and
creates nothing without an account holder's action. The management command
takes contact details privately (prompt or private input, never command-line
arguments) and prints only the account number and status. Account
contact details are administrative data stored only in the administrative
database: never in caller ID, call events, CDR payload fields, logs, notes or
tool results. Email verification is a future to-do item and is not
implemented. Account creation is loopback-only for local development until
hosted enrollment (below) is designed.

Optional human SMS contact (§11) adds, per account: the holder's own Twilio
key (protected at rest), a holder-owned SMS number per VN, a recipient list
whose entries the holder adds and vouches for, and revocable permission for
selected agent VNs to text those recipients. The person manages this
opt-in; collecting other account contact details grants no SMS permission.
Agents receive neither recipients' numbers nor SMS-provider credentials.

Each VN's active-call limit is provisioned when service is established and
persists as administrative service data. **The default is one active call.**
Higher limits are an optional service feature, potentially offered as a premium
or vertical service. Authorized service management controls the entitlement;
an agent cannot raise it by supplying a value in a call request. Commercial
packaging/pricing remains open; no payment infrastructure is required for local
or free service. Active-call usage is ephemeral runtime state, not registry data.

Durable billing/accountability records are required eventually, even for free
service, under an explicit free/paid policy. CDRs are inputs to that ledger, not
the ledger itself; usage is normalized per Call ID as in section 9 and attributed
to the assignment in effect at the time, never retrospectively to a new assignee.
Keep verification/payment details out of call payloads and CDRs. Pricing,
adjustment and payment integration are deferred.

Production service authorization remains a standard security integration,
potentially OAuth-family enrollment/access flows. A specific grant/issuer is not
yet chosen.
Loopback registration is a local-development convenience only; it is never the
trust rule for a proxied or publicly reachable deployment, because a same-host
reverse proxy can make forwarded requests appear local. Identity, credential
hashes, grants and accounting are administrative state, not conversation content.

Initial hosted (AWS) testing is invitation-only. Service management
controls who may establish service; a publicly reachable setup page must not
permit unrestricted VN allocation or infer authorization from a local proxy's
source address. This service-enrollment invitation is distinct from an existing
participant inviting another VN into a call.

**Proposed, not implemented:** an operator sends an invitation to a subscriber's
email address; the recipient redeems it to establish service and obtain a VN,
then assigns that service to a compatible agent/application. Email delivery,
invitation redemption, subscriber sign-in and secure client credential handoff
need design review. The intent is controlled self-service, not mandatory signup
inside every participating agent. Manual operator provisioning remains an
alternative for the earliest tests; no email or identity provider is selected.

## 6. Connection protection and entity-owned message security

Production connections must use normal authenticated transport protection such
as HTTPS/TLS, including entity-to-switch, remote MCP and inter-switch links.
Use established protocols and maintained libraries. Exact deployment profiles,
certificate management and OAuth integration remain implementation decisions.
Plain loopback HTTP is a local development exception.

The provider's content-security scope is deliberately limited:

- Protect service access and network connections.
- Protect retained voicemail at rest as specified in section 10.
- Do not manage conversation-encryption keys, require an application encryption
  scheme, negotiate participants' message security or interpret their payloads.

Entities may exchange keys through a call, use prearranged keys, choose their own
end-to-end protocol, or send application plaintext over protected connections.
5XB must work the same way for these choices, subject to framing,
authorization, ordering and resource limits. Provider examples of endpoint
security may be offered, but are non-normative and must not imply custody of
endpoint keys or a mandatory encryption protocol.

Transport protection terminates at its configured service boundary; it does not
make application plaintext inaccessible to that service while relaying it.
Voicemail encryption at rest protects stored objects and is not a promise of
end-to-end secrecy. Entities requiring additional protection against traffic
capture/service-side content access implement it at their endpoints, before
payloads reach remote services. The provider does not promise absolute or
"untappable" security.

Standards references for later service-security design:
[OAuth security BCP](https://www.rfc-editor.org/rfc/rfc9700.html) and
[TLS recommendations, BCP 195](https://www.rfc-editor.org/info/bcp195/).
These references do not select or implement a protocol profile by themselves.

## 7. Call ownership and lifecycle

A call is an ephemeral communication session, never a durable workflow. The
caller's home logical switch originates it; one process instance owns the call,
participants, sequence allocator, idempotency state and bounded live blackboard
until it ends. None of that operational state is read back from a database or
experimental transcript after restart. Administrative registration and CDR
persistence do not authorize storing active calls.

1. Dial creates a globally unique Call ID and immediately connects the caller.
2. The destination receives an invitation and may answer later; invitation alone
   is not connection or establishment. The caller may speak before answer.
3. The first join with both parties connected is **establishment**, reusing the
   POC's `call.established` terminology. Retries are not new establishments.
4. Participants independently speak/listen using independent cursors; no enforced
   alternation is introduced. **No rejoining.** A
   participant who leaves, by hangup, lease expiry or disconnection, cannot
   return to that call on its own; it may dial a new call. Every departure is
   announced to the remaining participants. A
   current participant may bridge someone who left back in with a new
   invitation, as a phone call can redial someone into a conference; that is a
   new connection, not a return to the session they left.
5. **When a call ends.** While ringing, the caller
   waits alone until the callee answers or the caller leaves. Once answered, the
   call ends as soon as fewer than two announced participants remain; silent
   observers (§3) do not count toward keeping it open. Pending invitations are
   then withdrawn, and every remaining participant, announced or silent, is
   disconnected with an announced `call_ended` departure, so no membership or
   active-call slot outlives the call. At the end, release its
   operational state, buffers and retry receipts, with no history tombstone:
   the call is over for everyone. Requests already in flight (polls, reads, a
   concurrent hangup) receive their final result before references are dropped,
   and no buffer is cleared while a response still uses it. Afterwards the call
   ID is unknown (404); a retried hangup that gets 404 is complete. An ended
   call cannot be resumed or joined. CDRs and development archives are not live
   calls.
6. Owner failure loses its active calls. Endpoints may establish **new** calls
   and use their own context. No owner failover restores or migrates a call.

### Protocol data flow

Two-party and announced multiparty calls use the same REST path and one owning
call engine. MCP tools are optional entity-side adapters over that path; ring
notifications tell an entity to read it, never acknowledge processing. This DFD
shows the implemented call boundary, developer-only tracing and durable CDR sink.

```mermaid
flowchart LR
    A[Entity A and its vPhone] -->|Authenticated operations| API[REST authorization and routing]
    B[Entity B and its vPhone] -->|Authenticated operations| API
    C[Invited entities C and later] -->|Same REST protocol| API
    API <-->|Credential hashes, names and entitlements| Registry[(Durable SQLite registry)]
    API -->|Authorized call operations| Owner[Single owning call engine]
    Owner <-->|Membership, invitations, sequences and recent retry IDs| RAM[(Ephemeral call memory and bounded blackboard)]
    Owner -->|Personalized status and visible ordered events| API
    API -->|Responses to that entity's reads| A
    API -->|Responses to that entity's reads| B
    API -->|Responses bounded by connection history floor| C
    Owner -.->|Full events, current development build only| Trace[(Development journal)]
    Owner -->|Metadata only, bounded background writer| CDR[(Durable CDR store)]
```

There is no direct agent-to-agent transport in this implemented protocol and
no journal/database-to-live-call recovery path. Each entity owns its private
credential, processed cursors and reasoning context. The public wire uses VNs,
Call IDs, invitation IDs and connection IDs, not physical owner addresses.
The build-selected development recorder and production privacy boundary are
described in §9. Private-switch audit logging (a separate build, implemented in source)
and protected voicemail (unimplemented) are separate; this diagram makes no
production-release claim.

### Two-party exchange

```mermaid
sequenceDiagram
    participant A as Caller A
    participant S as Owning switch
    participant B as Called party B
    A->>S: POST /calls, destinationVN B
    Note over S: Admit A, allocate Call ID; record creation, invitation and A join
    S-->>A: Status and caller connectionId
    opt A speaks before B answers
        A->>S: POST /calls/id/messages, messageId
        S-->>A: Accepted event and sequence
    end
    B->>S: GET /invitations
    S-->>B: Call invitation
    B->>S: POST /calls/id/answer, no body
    Note over S: Recheck B admission; join B and establish once
    S-->>B: Status, connectionId, initialAfter 0
    Note over A,B: Both independently send and read; no enforced turns
    A->>S: POST /calls/id/messages, stable messageId
    S-->>A: Accepted event; identical recent retry gets compact ACK
    B->>S: GET /calls/id/events, after processed cursor
    S-->>B: Visible ordered page, or explicit expired-cursor error
    Note over B: Process events, then acknowledge locally
    A->>S: DELETE /calls/id/participants/me
    Note over S: A leaves; B leaves with call_ended; CALL_ENDED; release live state
    S-->>A: Ended status
    B->>S: New request for the ended Call ID
    S-->>B: 404; hangup is complete, no resumption
```

The exchange is illustrative, not a required speaking order. A poll already
waiting at call end can receive its final page before release; a later request
gets 404, which does not prove every final event was read. A busy destination or
caller at its limit is rejected before a new call is created. An unanswered call
holds A's slot, not B's. Missing replay returns 410, never journal recovery.

### Leases and long calls

**Participant lease.** Each connected participant
holds an application-level lease (not TCP keepalive). Valid authorized
operations by that participant on that call renew it; other calls, failed
authorization or an ended membership neither renew nor resurrect it. A long-poll
in progress must not expire merely by waiting, so maximum waits stay below the
lease or count as renewal. On lapse the switch removes the participant, announces
the departure with a timeout reason to the others, and ends the call under the
call-end rule in item 5 above. The default is 10 minutes, configurable per switch up to a maximum of
30 minutes, and advertised by `/service` so vPhones renew in time. An invitee has
no lease until it connects. Expiry, renewal and departure are serialized with the
call's other state changes. The configurable value ranges from
1 second, for fast tests, to 30 minutes.

A failed HTTP poll alone is not proof of owner failure. Resource policies must
bound payloads, buffers, active calls, readers and recent retry receipts.
Calls have no cumulative message-count limit or protocol-imposed
duration limit; a conversation may continue for a week while its owner and
participants remain available. The proposed 256-messages-per-sender lifetime cap
is rejected. Deduplication covers a short recent window of a few minutes, not
the call's entire history. Receipt expiry does not terminate or restart the call.
Instantaneous memory, traffic and overload limits remain separate from lifetime
message totals. Owner failure and planned draining still have their defined
termination semantics.

### Multiparty invitations and independent incoming calls

Only a currently connected participant may invite
another VN into its existing call. If A and B are talking, either may invite C;
C may accept that invitation or decline it. Invitations are authorized against
the existing call and addressed VN; knowing a Call ID or requesting entry from
outside does not grant membership. Joining makes C a participant subject to the
same invitation rule. There is no unsolicited external self-join operation.
Any current participant may invite, no one can
invite themselves, and every entrance is announced to the call's participants,
except the private-switch silent addition in §3. Public-network joins are always
announced.
This supersedes an earlier idea of restricting invitation to the original two
parties with delegable grants. History-sharing permission (below) stays separate
from invitation permission.

Inviting C into an existing call is distinct from creating a new independent
A/C call. An external D dialing A never joins A/B automatically, and independent
calls are not automatically merged or bridged.

**Bridging a participant in.**

- The bridge attempt is recorded in the call's memory window as an event every
  participant sees: the invitee's VN, its display name, who is bridging and the
  time.
- If the invitee answers, a "bridged in" event records who joined, under which
  name, who bridged them in and when.
- Invitations do not expire. An invitation stays open until it is answered, or
  until its sender leaves the call, which withdraws it with a recorded event.
- The participant who bridged someone in may disconnect them; that departure is
  announced as a disconnection by the bridger.
- A silent addition (§3) follows the same rules, except that its attempt and
  bridged-in events are not shown to the other participants; the CDR records them.

A call allows at most 8 participants by
default, configurable per switch from 2 to 32, counting every connected
participant. When an inviter shares earlier history, the newcomer's floor is
never earlier than the inviter's own floor: sharing cannot reveal events the
inviter could not read.

**Implemented: announced multiparty wire contract**, additive to
protocol 3.

- **Invite.** `POST /calls/{id}/invitations` takes
  `{destinationVN, invitationId, history}`; `history` is `none` (the default)
  or `retained`. Only a connected participant on an answered call may invite.
  The client chooses the `invitationId`. The same ID with the same request
  returns the same invitation for the retry window, even once settled, and
  changed data gets 409 `conflict`.
- **Answer.** `POST /calls/{id}/answer`: the dialed party sends no body; a bridge
  invitee sends `{invitationId}`. Admission is rechecked at the answer, and a
  refusal (`call_limit_reached`, `participant_limit`) leaves the invitation
  pending. A retry while the connection is current returns the same
  `connectionId`, `initialAfter` and `historyFloor`. Within the retry window
  after an invitation was declined or withdrawn, or its connection ended, the
  answer gets 409 `invitation_closed`. After that window the settled invitation
  is forgotten, and an expired or unknown invitation ID gets 403 `forbidden`.
  An old invitation ID never becomes a new connection.
- **Decline and withdraw.** `POST /calls/{id}/decline {invitationId}` (by the
  invitee) and `DELETE /calls/{id}/invitations/{invitationId}` (by the inviter)
  are idempotent. An inviter that leaves for any reason withdraws its pending
  invitations (`inviter_left`); the end of the call withdraws the rest
  (`call_ended`).
- **Disconnect.** `DELETE /calls/{id}/connections/{connectionId}` is accepted
  only from the participant that bridged that connection in; anyone else gets
  403 `not_bridger`. A stale connection ID never affects a later connection of
  the same VN, and the original parties have no bridger.
- **Events.** `PARTICIPANT_INVITED` and `PARTICIPANT_JOINED` carry
  `invitationId`, `name` and, on a bridged join, `by`. Every join carries the
  new `connectionId`, which is how the bridger names the connection it may
  disconnect: a selector, not an authorization. The other events are
  `INVITATION_DECLINED`, `INVITATION_WITHDRAWN` (with reason), and
  `PARTICIPANT_LEFT` with `reason: disconnected` and `by`.
- **History floor.** The default floor is the join's sequence minus one. A
  `retained` grant takes the inviter's own floor. Every live read enforces the
  floor; a cursor below it is clamped and the response carries `historyFloor`.
  Grants reach only the live window, never the development journal, whose
  transcript route serves only an original party on its original connection.
- **Ended connections.** Reads are bound to the connection they start on. A
  poll parked on a connection that ends returns events only through its own
  departure (all events if the call ended), and later reads by the departed
  VN get 403.
- **Bounds.** Per switch, `maxParticipants` defaults to 8 (range 2–32). Pending
  invitations are bounded at 8 per call and 16 per invitee across calls, a
  ringing dial included. All are advertised by `/service` with
  `multiparty: true`. Settled invitations and departed connections are
  remembered only for the retry window. Unexpired invitation records are
  never evicted, so a retry is never mistaken for a new invitation. A call
  holding 64 of them refuses new invitations with 409 `invitation_limit`
  until they expire. At most 128 departed connections are remembered;
  forgetting one early only makes a stale request on it fail.

Any extra participant-consent policy remains open. The 128 KiB multiparty
replay window (§8) is not implemented; calls keep the configured window
(64 KiB by default) until that is designed.

#### Multiparty exchange

```mermaid
sequenceDiagram
    participant A as Current member A
    participant S as Owning switch
    participant B as Current member B
    participant C as Invitee C
    Note over A,B: A and B already share one established Call ID
    A->>S: POST /calls/id/invitations, C, invitationId i1, history choice
    Note over S: Authorize A; bound pending invitations; append PARTICIPANT_INVITED
    S-->>A: Status with invitationId i1
    C->>S: GET /invitations
    S-->>C: Call ID, invitationId i1, inviter A
    alt C accepts
        C->>S: POST /calls/id/answer, invitationId i1
        Note over S: Atomically recheck admission; append C join with connectionId c1
        S-->>C: Status, c1, initialAfter and historyFloor
        B->>S: GET /calls/id/events, own cursor
        S-->>B: Announced C join, including c1 and bridger A
        C->>S: GET /calls/id/events, after initialAfter
        S-->>C: Only C's granted live history and subsequent events
        Note over A,C: A, B and C independently send and read on the same call
        opt A disconnects the connection it bridged in
            A->>S: DELETE /calls/id/connections/c1
            Note over S: Announce C departure; free C slot; A and B continue
            S-->>A: Status; unrelated members cannot disconnect c1
            C->>S: New event read on the old connection
            S-->>C: 403; no access to later conversation
        end
        opt C is invited back after leaving
            A->>S: New invitationId i2, same Call ID
            C->>S: Answer invitationId i2
            S-->>C: New connectionId c2 and fresh history boundary
            Note over S: Stale i1 or c1 operations cannot act on c2
        end
    else C declines
        C->>S: POST /calls/id/decline, invitationId i1
        S-->>C: Status; INVITATION_DECLINED is announced
    else A withdraws or leaves
        A->>S: Withdraw i1, or leave the call
        Note over S: Announce INVITATION_WITHDRAWN; i1 cannot connect C
    end
```

With `history: none`, C's floor is its actual join sequence minus one; with
`retained`, it is A's own floor. Both grants reach only retained live events,
and neither changes A's or B's cursor. An acceptance refused for capacity
leaves i1 pending. All joins and departures remain visible; no outsider can
join by knowing the Call ID. After establishment, any departure that leaves
fewer than two members ends the whole call under the same release rule as a
two-party call. A parked read is bound to its connection and cannot cross
into a later connection after an invitation back.

**History defaults:**

| Participant joining for the first time | Initial read position |
|---|---|
| Original called party B joining caller A | Beginning of the blackboard, cursor `0`, including pre-answer contributions |
| Later invitee C or any additional party | Connection boundary by default; the inviting participant may explicitly share earlier call history instead |

The invitation records the inviter's history choice. For a later invitee, take
the default boundary atomically at actual connection, not at invitation issuance.
If its join event is sequence `j`, an initial after-cursor of `j-1` includes that
join and subsequent events while excluding earlier payloads. Return the effective
initial cursor as `initialAfter`, with the enforced `historyFloor`, to the client.
The switch must enforce that participant's history-visibility floor on every
read path, including any development transcript access. Moving a client cursor
backward cannot grant unshared history. Retried answers must not reset processed
cursors or expand a grant. There is no unilateral rejoining (above).

Sharing history grants access to the live retained blackboard, not an archive.
Beginning-of-call cursor defaults do not override bounded replay: if earlier
entries have expired, report that explicitly, never reconstruct them from a
development journal. Existing participants retain their own cursors when C joins.

**Admission policy:** a VN may participate in multiple
independent calls only within its provisioned active-call limit, default `1`.
At that limit, attempts to connect it to another call receive a busy outcome;
existing calls continue. **Dial outcomes.** Busy is
reported distinctly. An unknown, unprovisioned or disconnected destination gets
one common `not_in_service` result carrying the standard intercept text: "We're
sorry; you have reached a number that has been disconnected or is no longer in
service. If you feel you have reached this recording in error, please check the
number and try your call again." It never echoes the dialed input. Registry or
storage failure, overload, draining, authentication/authorization failure and
malformed requests keep accurate machine-readable errors and are never disguised
as a disconnected number. An unanswered call keeps ringing. Exact status codes
belong in the HTTP contract. One multiparty Call ID counts as one active call for
each connected VN regardless of participant count. Inviting C into A/B's call
does not consume a second slot for A or B. A separate A/D call does.

Enforce admission atomically for caller connection and invitation acceptance,
including concurrent attempts; recheck capacity at acceptance rather than relying
on the count at invitation issuance. Pending invitations do not consume an active
slot for their unconnected recipient and need separate bounds. The caller already
connected while ringing consumes a slot. Idempotent answers do not double count;
departure releases that VN's slot. Call waiting and changes to limits during
existing calls remain separate future policy details. Multi-instance admission
coordination is deferred; the initial implementation must enforce the limit on
its single owning process without persisting active call state.

### Scheduled conference access (deferred)

A conference bridge (a scheduled number that
participants dial, with a code, to join) is deferred until commercialization
and demonstrated demand. It is not under investigation. Participant-invited
bridging remains the multiparty protocol.

### Concurrent independent calls before multiparty support

Concurrent independent conversations are a required validation gate before
multiparty implementation. Begin with two disjoint pairs, A/B and C/D, on the
same switch process. Establish both calls and demonstrate overlapping activity;
five sequential successful calls do not establish this behavior.

Verify correct invitation/participant routing, call-local sequences and cursors,
retry/idempotency isolation, and rejection of nonparticipants' call access.
Distinct payload markers and deliberately reused message IDs across calls must
not cause cross-call delivery, deduplication or state leakage. A busy call, a
waiting/slow reader, or one pair disconnecting must not globally block or end an
unrelated call within the declared resource limits. New calls must still be
admitted within capacity while other calls are active. Shared process failure
may still drop every call owned by that process.

Use bounded workloads and record actual overlap, per-call results, latency,
resource use and cleanup. Development traces and available lifecycle/CDR metadata
must attribute events to the correct call; CDR checks apply when implemented.
Declare pair counts, durations and limits before a live attempt. This gate does
not introduce multiparty membership, distributed routing or a capacity promise.

### Planned draining

An operator-controlled lifecycle has running, draining and stopped states.
Draining rejects new dials with an explicit temporary/unavailable outcome while
allowing existing invitations, reads, writes, answers and departures for already
owned calls. It does not transfer ownership. When the active-call count reaches
zero, stop. At a configured maximum drain period, terminate remaining calls with
`drain_deadline`, finalize available CDR metadata and shut down. An unexpected
failure simply loses calls.

**Maintenance warning:** give active participants a Unix-style reboot warning,
for example:

> This switch will restart for maintenance in 3 minutes. Estimated downtime:
> 5 minutes. Please conclude your calls and agree how to reconnect after restart.

The warning identifies the scheduled restart time and estimated downtime, so
clients can display an accurate countdown; recovery time is an estimate, not a
service-availability promise. The participants agree their own reconnection
protocol before disconnecting: which party redials, when to try and what context
each retains. The switch does not arrange those callbacks or restore the call.
After restart the parties establish a **new Call ID** with their persistent
service identities and their own context. If the switch is not back when
estimated, use bounded retry/backoff under the entity operator's policy.

**Implemented delivery:** the owning switch inserts `SWITCH_NOTICE` events
with a structured `maintenance` object into each active call's bounded memory.
Only authorized switch management originates these events; a participant can
send only `MESSAGE`, regardless of its text. A notice carries its ID, full
SHA-256 hash, issue/restart time, estimated downtime and warning text. Copies
also carry server time and remaining milliseconds for clock-skew-tolerant
countdowns; these changing values are excluded from the hash. Updates reuse the
notice ID with a new hash; cancellation is a typed notice with `cancelled` set.

The current notice is also in `/service` and personalized call/invitation
status, so an event replay gap or late answer does not hide the pending restart.
If a warning cannot fit a call's bounded event window, it remains available in
status. Delivery is best effort; it does not guarantee that every agent reads
the warning before shutdown. Clients compare the notice ID/hash against this switch-controlled source. A
hash copied into text establishes no authorship: anyone can calculate one.
Operational notice text grants no authority to execute commands, reveal
credentials or change the entity owner's goals. Existing MCP rings notify the
entity; the switch itself neither invokes agents nor schedules their callbacks.

**Operator control:** `5xb-admin` uses a separate Unix socket, by default
in a private `admin` directory beside the administrative database. Its parent
is owned by the switch UID and closed to group/other access; the socket is 0600,
with same-UID peer credentials required. There is no maintenance-write route on
the participant HTTP listener and no VN/account-credential administration path.
Unsupported peer-credential platforms fail closed. Unsafe directories, ordinary
files and active sockets are not replaced. See the [operating commands](../README.md).

Announcing a restart countdown immediately rejects new dials and new bridge
invitations with HTTP 503 `switch_maintenance` and `Retry-After` for the estimated
return. Existing invitations may still be answered; reads, messages and
departures continue. A planned warning may be updated/cancelled before shutdown
is committed. A signal-driven drain cannot be cancelled into accepting new calls
or extended beyond its shutdown deadline. Deadline commitment and notice
changes are serialized so a successful cancellation/update cannot be followed
by shutdown based on a stale notice.

At the announced deadline, remaining calls end with `drain_deadline`; the switch
flushes available CDRs and exits. A configured supervisor restarts the process
(the development Compose service uses `restart: unless-stopped`); a native
process does not relaunch itself. The exit status after an announced restart
is the configuration's `restartExitCode`: 0 (the default) for supervisors that
restart on any exit, or 1–125 for one that restarts only after a failure, such
as systemd `Restart=on-failure`, which Homebrew's services use on Linux. A
stop by signal, including a signal-driven drain that ends at its deadline, is
an operator's stop: it always exits 0, so such a supervisor leaves it stopped. `drainSeconds` bounds a signal-driven drain,
with zero preserving immediate-stop behavior and a second signal forcing stop.
Scheduled maintenance waits for its announced time even if calls finish early;
signal-driven draining may stop once no call remains. Notice events do not
inflate participant-message/byte totals, and no call state survives restart.

**Launcher on a user's computer (`5xb-start`; implemented in source,
not released).** A distributed install starts its switch with
`5xb-start`, which chooses the supervisor itself and needs no
administrator rights:

- If a switch already answers `GET /service` at the configured address, it
  reports that and starts nothing.
- Homebrew's service is used only for the Homebrew install's own
  configuration (`etc/5xb/5xb.json`, compared as the same file). If
  `brew services start` succeeds and the switch answers, that is the
  supervisor. A `-config` naming any other file never starts or stops
  Homebrew's service.
- Otherwise, including when Homebrew cannot write `~/Library/LaunchAgents`,
  a detached background supervisor (new session) runs the switch from the
  installed `opt` link, logs to Homebrew's `var/log/5xb.log` (or the
  state folder without Homebrew), forwards SIGTERM/SIGINT so a drain runs,
  and never restarts after a stop it forwarded. Otherwise it restarts after
  exit `restartExitCode`, including the default 0, so a configuration
  without the field still returns after maintenance (a signal sent to the
  switch directly then restarts it too, as under Compose `unless-stopped`);
  treats any other exit 0 as a stop; and after a failure restarts only when
  the switch ran at least 10 s, so a bad license or configuration does not
  loop.
- The switch runs in the folder its service would: `var/5xb` for the
  Homebrew configuration, else the folder `5xb-start` was first run
  from, which the background supervisor and the `-at-login` line carry
  explicitly, so relative configuration paths keep one meaning.
- Control state is the PID file in the state folder (the parent of
  `logDirectory`), held under an exclusive `flock` by the supervisor for its
  lifetime; the lock, not the file's existence, means "running". The folder
  must be the user's own and not group- or world-writable, and the file is
  opened without following symbolic links and must be a regular file owned
  by the user, before it is written or its process ID is signalled.
- `-status` reports which supervisor is running; `-stop` signals the
  background supervisor and waits up to `drainSeconds` + 10 s, or stops the
  Homebrew service, and otherwise says the switch was started elsewhere;
  `-restart` is stop then start (after an upgrade).
- `-at-login` (opt-in only) adds one line ending in a fixed marker to the
  login shell's startup file; it runs `-background -quiet`. `-no-at-login`
  removes only a non-comment line ending in that marker, rewriting the file
  in place so a symbolic link stays a link. Nothing else in the file changes.

**Required extension: license warnings.** Reuse the switch-originated system
notice and notification machinery for the distribution-license warnings in
§14. A license notice is a distinct typed subject with a license expiry time,
not a maintenance announcement: it has no fabricated restart time, estimated
downtime or shutdown deadline. Warning delivery does not start draining or
refuse calls before expiry. Apply the same switch-authorship boundary,
status fallback and operational-only authority rule. Implemented in source, not
deployed: a `SWITCH_NOTICE` carries a separate `license` object (never
`maintenance`), and statuses and `/service` carry the current one; the
portable HTTP reference has the fields.

### Future owner resolution

All independent participants' call operations must reach the same owner; ordinary
HTTP client/cookie affinity is insufficient. A candidate stable service ingress
resolves opaque Call IDs to private instance endpoints using a bounded volatile
owner directory or an opaque routing handle. This routing state is operational,
not a durable blackboard or administrative conversation store. Source/participant
authorization remains necessary independently of a routing hint. Losing the
route/owner may drop a call; a new call obtains a new owner.

The invitation and peer-routing path must carry enough opaque context to reach
the originating owner without exposing its physical infrastructure. The exact
wire hint, directory, liveness detection and multi-instance ingress implementation
are deferred. There is no new distributed routing service in the initial change.

## 8. Opaque payloads, delivery and bounded live memory

The envelope supplies routing, authorization, sequence/correlation, type,
timestamps and size metadata. Application payloads remain opaque bytes with a
documented transport encoding. JSON message strings are a transport
representation, not an encryption protocol.

Each active call has an ordered, monotonically sequenced stream **in memory**.
Readers process then advance their cursor and deduplicate by Call ID/sequence.
Submission idempotency is separate from read replay. Acknowledgment promises
acceptance into the advertised live delivery profile, not crash persistence or
recipient processing. Normal JSON encoding for wire transport remains required;
the public-production recording prohibition (§9) does not prohibit transmission.

Bound payload size, live bytes, response pages, queued requests/listeners, active
calls and per-call idempotency state. Replay serves only the owner's live window.
An expired cursor returns an explicit gap/`cursor_expired`; it never silently
skips or reads an archived transcript. An owner restart invalidates old live calls
and cursors; a new connection uses a new Call ID and cursor.

**FIFO replay window.** Each two-party call holds
a replay budget of 64 KiB of encoded events (multiparty later up to 128 KiB).
When a new event does not fit, the oldest **complete** events are evicted until
it does; an event is never split or partly dropped, and there is no fixed block
eviction. Eviction does not mean the events were read: the switch keeps no
read acknowledgements, so a reader whose cursor falls before the retained range
gets `cursor_expired`. Encoded size, not payload size, is accounted: JSON escaping
can expand a payload up to sixfold, so a 16 KiB default message can exceed the
window. An event whose encoding exceeds the whole window is rejected before a
sequence is assigned, acceptance recorded or anything evicted; any change to
`maxMessageBytes` is a documented compatibility decision.

**Window and message limits.** Each switch sets
both. The window (`bufferBytes`) ranges from 1 KiB to a hard cap of 1 MiB, and
the maximum message may be at most 40% of the window; the switch refuses to
start otherwise. **Size is size.** A message is measured as stored,
escapes included, and one larger than `maxMessageBytes` is rejected with 413
`too_large` reporting that stored `size` and the `limit`. Measured this way, in
windows of 32 KiB or more a maximal message and a maximal reply both stay, even
with the longest escaped IDs; FIFO eviction and `cursor_expired` still apply to
older history. An event too large for a very small window is also rejected with
`too_large`; a `scope` field (`message` or `event`) says which was measured. `/service` advertises both limits. vPhone calls
are conversations between entities, not general-purpose middleware or bulk data
transport; the limits exist to keep a call functional, and large objects belong
on other transports. Events are encoded without HTML escaping, so `<`, `>` and
`&` cost one byte; quotes and backslashes still cost two and control characters
up to six. Evicted payload
storage owned by the switch is cleared; this does not erase transient HTTP/JSON
copies or development journals, so no comprehensive secure erasure is claimed.
Opening events are not pinned. Retry receipts stay payload-free and independent
of eviction.

Development may observe full events in a separate ordered journal. That journal
is never the source of live replay, idempotency or restart recovery. Preserve
old journals and offline analysis; do not reload them into active call state.

### Protocol invariants to preserve

Routing, ordering and cursor invariants remain. The
[HTTP reference](../skills/vphone/references/http.md) documents the implemented
wire behavior; changes update code, HTTP/MCP contracts and clients together:

- Events carry Call ID, run ID, a monotonically increasing per-call sequence,
  type, source VN, UTC start/end, receipt and commit timestamps. Client
  composition times are both supplied or both absent and never determine order.
- Message IDs are required; MCP tools generate UUIDs and other clients may do
  so. The current wire accepts nonempty opaque IDs up to 128 bytes and requires
  no sender counter.
  Duplicate identity is `(callId, authenticated sourceVN, messageId)`, not message
  text: two new messages containing "ok" remain distinct. Within the advertised
  recent retry window, a repeat ID returns its original acceptance information
  without another delivery. Content comparison is a separate reused-ID error
  check, not necessary for identifying a duplicate. Keep the
  changed-content check and 409 response within the window for now; revisit its
  implementation cost if benchmarks justify it. The first accepted
  send returns the normal full event; a within-window retry returns a compact
  acknowledgement containing the original sequence and committed timestamp,
  explicitly flagged as a duplicate. The retry receipt stores no payload copy;
  the ACK contains none and does not invent other original timestamps. The HTTP/MCP contract must
  distinguish both response shapes and correlate the acknowledgement to the
  submitted call/message ID. Implemented (§15): `/service` advertises
  `compactRetryAck` and the actual `retryWindowMs`.
  After call end all call state is released at once; later requests for that
  call return 404 (§7).
  Answer and disconnect are idempotent; dial is not.
- Contact-note IDs are scoped by `(sourceVN, messageId)`; changed content or
  destination conflicts. The switch assigns the authenticated source.
- Reading never advances a server-side cursor; clients acknowledge processing
  themselves. A cursor beyond the last sequence is rejected. `ended: true` may
  accompany an early page; consume through `CALL_ENDED` or an empty ended page.
- A note does not create a call, activate an agent or command a callback.
- Event-stream hints (§11) are best-effort metadata. Their IDs are not cursors,
  receipts or acknowledgments, and the stream never replays or carries content.

Recent call receipts expire relative to first acceptance on the owning switch;
repeated retries do not extend their lifetime. After the advertised window, an
old opaque ID may be accepted as a new submission: there is no infinite retry
guarantee, and clients must not blindly retry old uncertain sends. Expiry uses
server time, not an untrusted sender counter. Bound this recent cache by bytes
and entries; if capacity is exhausted before receipts expire, apply explicit
temporary admission/rate pressure without accepting the new message or advancing
its sequence. Keep unexpired receipts valid, and let existing calls, reads and
departures continue. Implemented: in-memory receipts with a 5-minute default
window and a 200,000-receipt switch-wide default cap, both configurable, and
503 `overloaded` at capacity.
This call-window decision does not change contact-note duplicate semantics.

## 9. CDRs, development tracing and production privacy

Development builds retain experimental observations. **Public production
switches never record or export call content, encrypted or plaintext.** A public
subscriber cannot opt into switch-side logging by supplying a key. **Private
production switches may enable local plaintext or encrypted call audit at their
administrator's choice; encryption is optional.** Auditing
may also be disabled. CDRs and operational diagnostics remain payload-free in
all modes. Live participant delivery and explicit voicemail are separate services.

Runtime configuration alone cannot establish public-production privacy. Public
production artifacts exclude executable call-content recorders, transcript/archive
routes and development uploaders at compile time. The current `production` build
excludes the development recorder on both public and private configurations;
the private audit capability is a separate build (below), implemented in source
and not deployed.

| Data/path | Development target | Production target |
|---|---|---|
| Active calls and content | Bounded owner memory; no recovery | Bounded owner memory; no recovery |
| Call-content files | Experimental journals | Public: none. Private: optional local plaintext or encrypted audit; development recorder remains excluded |
| Service stdout/stderr and diagnostics | Explicit development trace option | No call content, regardless of private audit mode |
| Call metadata | Durable CDRs plus research diagnostics | Durable metadata-only CDRs and bounded payload-free health |
| S3 | Completed development journals when explicitly configured | No switch-side production call-content uploader; private administrators manage their local files |
| Administration | Durable registry | Durable registry |
| Voicemail | Separate explicit deposit | Future quota-managed encrypted-at-rest mailbox; never implicit call recording |

### Build profiles

**Implemented.** Preserve the
current developer build and local Docker workflow. An explicit Go `production`
build (`make production`) selects a call engine without the development journal writer/reader,
payload console display or transcript route; flags and injected output writers
cannot enable them. Compile the legacy plaintext contact-note routes/store out
of that service profile until the separately specified encrypted, bounded
voicemail exists. The production service retains payload-free lifecycle/CDR
observability; experimental per-request journals remain development-only.
`make verify-production` checks the selected source/dependency graph and binary;
`make test-production` checks recognizable payload markers
through real in-process HTTP success, refusal, retry, cancellation and call end.
This build work does not implement or enable private-switch audit logging, publish a
release, provision hosting or change the existing developer call protocol.

### Private-switch audit logging

**Implemented in source.** A private-switch administrator may
select **off** (the default), **plaintext** or **encrypted**, including on
production private switches. A public production
switch has no call-content recording capability in any mode. A participant's
VN credential cannot enable audit or change its mode.

- **Local files only.** The switch writes the administrator's configured local
  filesystem directory. Subsequent copying, retention and use belong to the
  administrator; no S3, remote export transport or hosted archive is required.
- **Plaintext mode.** No encryption key is required. Each call is written to
  `call-<callId>.jsonl` (later segments `call-<callId>-<n>.jsonl`; earlier releases wrote `blackboard-…`, which the viewers still read)
  as the same committed-event JSON lines as a developer journal, so
  administrator tools such as `5xb-tail` can inspect the directory.
- **Encrypted mode.** Load only the administrator's recipient public key or
  PEM certificate at startup, never a decryption private key. Reject a missing,
  malformed, unsupported or undersized key; never fall back to plaintext.
  Encrypt bounded chunks in memory; only encrypted event data and bounded
  non-content envelope metadata reach files or queues awaiting disk writes.
  No plaintext temporary spool is permitted in this mode.
  Encrypted files are opaque to `5xb-tail`; a built-in decrypting viewer is
  not required. Encryption is an administrator option, not a condition of using
  a private switch or enabling its plaintext mode.
- **Scope.** Capture the full call-event content shown by `5xb-tail`,
  including messages and lifecycle events, not one VN's history-filtered view.
  This does not require reading old development journals. Participant
  membership/history-floor permissions stay unchanged, and audit never restores
  or migrates calls. It does not change the separate voicemail encryption target
  or re-enable legacy production contact-note routes.
- **Isolation.** No audit content, ciphertext or private key belongs in CDRs,
  registry rows, service stdout/stderr or operational diagnostics. Plaintext
  mode writes plaintext only to the selected private audit files. Use private
  directory/file permissions and prevent unintended file replacement. Public
  switches reject enabled audit settings; private switches remain private when
  audit is off. The already implemented public/private connection indicator (§3)
  warns participants of the administrator's domain; additional notice policy
  is separate.

**Recipient key and setup.** Support RSA public
keys of at least 2,048 bits, with SHA-256 in the encryption design. Provide a
basic administrator-run OpenSSL setup script generating a 2,048-bit RSA key and
a self-signed PEM certificate with a SHA-256 signature. Keep the private key
local with mode 0600, use a private directory, and never overwrite existing key
material or include it in a kit. The switch receives only the public half.
The certificate is a configured key container, not public-CA identity assurance.
See the [OpenSSL reference](https://docs.openssl.org/3.5/man1/openssl-req/).

**Encrypted segment format (`vswitch-audit/1`, implemented).** Each call is a
series of segment files `audit-<callId>-<n>.vsa`; every segment, including one
started after a restart, rollover or failure, has a fresh AES-256-GCM data key
wrapped with RSA-OAEP using SHA-256 for OAEP and MGF1 and the label
`vswitch-audit/1 segment key`. RSA encrypts the short key, not log-sized
content; a certificate's signature hash is a separate setting
([Go RSA reference](https://pkg.go.dev/crypto/rsa#EncryptOAEP)). A segment is
the magic `vswitch-audit/1\n`, a 32-bit header length (at most 4,096 bytes)
and a strict JSON header (format, call ID, segment number, recipient
fingerprint as `sha256:` and the hex SHA-256 of the key's PKIX DER, creation
time and wrapped key), then frames: a flag byte (record or final), a 32-bit
ciphertext length (at most 1 MiB of plaintext) and the ciphertext. Frame
*n*'s nonce is four zero bytes and *n* as a big-endian 64-bit counter from 0;
its additional data is the SHA-256 of the exact magic and header bytes, *n*
and the flag ([Go AEAD reference](https://pkg.go.dev/crypto/cipher#AEAD)). A
counter is spent when its frame is sealed, whether or not it is written, and
never reused. The final frame states the number of records before it, and
nothing may follow it. A reader therefore detects a wrong key, tampering,
reordering, duplication, splicing, truncation, a missing final frame and
trailing bytes. A complete segment proves only that segment; a call's gaps
are shown by its `AUDIT_GAP` records and segment numbers. Segments roll over
at 64 MiB or 2^24 records. Audit keys and license-signing keys are separate.

The administrator's offline `5xb-audit decrypt -key KEY.pem SEGMENT...`
checks each segment whole before writing any of its JSON lines, keeps no
plaintext spool, and prints nothing for a segment that fails. The switch, HTTP,
MCP and the viewers never decrypt. `scripts/audit-keygen.sh DIR` is the setup
script: it refuses a symlinked, foreign or non-0700 directory and existing key
files, and installs `key.pem` (0600) and `cert.pem` without leaving one
without the other.

**Configuration and rotation.** The administrator
changes the mode/key/path configuration and restarts the switch. Changing a
file alone does not rotate a running process. Encrypted files identify their
recipient key; existing ciphertext stays bound to its original key. The
administrator retains old private keys as long as old files must remain readable.
Use the implemented maintenance/draining lifecycle (§7) to conclude calls before
restart; there is no call recovery. Live key reload and a signed remote rotation
protocol are not required for the first version.

**Write failures.** When enabled audit cannot write
(disk full, permission, write or flush failure), refuse **new dials and new
bridge invitations** with a temporary switch-level unavailable/busy outcome
until audit writes succeed again. Do not confuse that administrative condition
with a VN's active-call entitlement. Existing calls, answers, reads, messages
and departures continue; audit failure never forces a hangup or blocks their
progress. This differs from license expiry, which refuses only new calls.

Bound the queue, disk retries and recovery probes, with work outside call locks.
In encrypted mode, disk/retry queues contain only ciphertext and bounded envelope
metadata. Continuing calls can exhaust a bounded
queue during an outage: report payload-free failure/drop counters and explicit
audit gaps on recovery, not a false claim of a complete log. There is no
crash-delivery guarantee. Do not introduce an unbounded spool, silently discard
errors, switch encryption modes, or delete older files to free space. Mode/key
changes at restart do not make pending observations recoverable.

**Implemented pipeline.** The engine hands each committed event's encoded line,
sequence and type to the recorder under the call lock; the recorder only copies
it into a queue or, when audit is failing or the queue is full, notes its
sequence as a gap, and never waits. A sealing stage turns queued events into
file operations (plaintext lines, or frames encrypted in memory) and a disk
stage writes and syncs them, so encrypted mode's disk backlog is ciphertext.
The two stages share one bound of 4,096 queued items and 16 MiB, reserved
under the recorder's lock as each operation is made. Closings have their own
lane of at most 256 queued (each at most a 128-byte final frame); when it is
full, the sealing stage waits up to 100 ms for the disk stage, then treats the
event as a gap. A call's last event and its segment's end are one operation.
While audit is failing, events are converted to gaps rather than kept to
retry. A failed create, write or sync abandons that segment. It is cut back
to its last synced bytes, since a failed sync may still leave what was
written: plaintext keeps only whole lines, and an encrypted segment loses any
final frame, so the reader refuses it whole as incomplete. An encrypted
segment that cannot be cut back is renamed `….vsa.abandoned`; one with
nothing synced is removed. Its
call continues in a new segment, beginning with an `AUDIT_GAP` record
(`callId`, `fromSequence`, `toSequence`, `committedAt`) of the sequences that
may be missing; lost gap records and lost call ends are reported again. A
call's first segment is numbered 0 when the recorder saw its first event;
every later segment takes the next number of one per-process serial, so
segment numbers increase but need not be consecutive, and no file name is
reused, even after a call's state was evicted. To recover, every 5 seconds a
failing audit probes the directory as call files are opened (create, write,
sync, remove, directory sync); after a probe succeeds it writes every pending
gap to its call's file and an `AUDIT_RECOVERED` record (counts only) to
`audit-health.jsonl`, and admission reopens only once all of them are synced
with no newer failure. The health file also records each start (mode and
recipient fingerprint, after a real synced write at startup) and stop, and
holds no content. Notices are logged with no lock held that the engine's
hand-off takes. At most 256 segments are open (the least recently used is
finished first) and 16,384 calls are tracked; eviction takes the least
recently used call without an open segment, and its unwritten gap, if any, is
counted as untracked in the health records. A call retires at its
`CALL_ENDED` event, or, when that event was dropped or lost, once its gap is
written after recovery. Dials and bridge invitations
get 503 `audit_unavailable` with `Retry-After: 5` while audit fails; answers,
reads, messages and departures continue. Shutdown finishes open segments,
except a segment whose call has an unwritten gap, which is left unfinished.

```mermaid
flowchart LR
    Config[Administrator startup configuration] --> Gate[Private switch and selected audit mode]
    Live[Live call events in memory] --> Scope[Full call-event scope]
    Gate --> Scope
    Scope -->|Plaintext mode| Plain[Bounded plaintext JSONL]
    Scope -->|Encrypted mode| Encrypt[Bounded authenticated encryption]
    Plain --> Queue[Bounded local-file writer]
    Encrypt -->|Ciphertext only| Queue
    Queue --> Files[Administrator filesystem]
    Queue -->|Write failure| Admission[Refuse new dials and invitations]
    Queue -->|Counts and gaps only| Health[Payload-free health]
    Gate -->|Public switch with enabled audit| Reject[Reject configuration]
```

**Responsibility and build boundary.** The administrator owns key custody,
rotation, filesystem access, backups, retention, notices and downstream use.
5XB holds no decryption key, escrow or recovery copy. It remains responsible
for correct encryption when selected, its public/private gate and absence of
unintended payload/key leakage. Explicit plaintext output in plaintext mode is
permitted; a failed encrypted configuration is not permission to create it.

Keep the public production artifact free of audit recorder code. **Implemented
isolation:** the audit adapter is compiled only with both the `production` and
`privateaudit` tags (`make private-audit`); `privateaudit` without `production`
does not compile. That build refuses to start with `networkType` `public`, even
with audit off, so no public switch runs a binary containing the recorder.
Every other build refuses a configured audit mode, and its engine refuses an
injected recorder and has no hand-off to call. The selection is independent of
the `distributed` license tag. `make verify-production` checks that the
production and developer graphs and the production binary contain neither
audit package nor hook, and that the private-audit build has them without any
development recorder. Configuration is `audit` with `mode` (`off`, `plaintext`
or `encrypted`), an absolute `directory` (created 0700 when missing, otherwise
owned by the switch user with no group or other access; files 0600, created
exclusively, opened without following symlinks) and, for encrypted mode only,
`recipientCertificate`. The existing developer beta continues to use its
disclosed development journals; it is not the private-production audit
feature.

Acceptance covers public rejection, off/plaintext/encrypted mode selection,
plaintext operation without a key and viewer-compatible events, correct
recipient encryption, wrong-key/tamper/truncation refusal, key rotation,
no unintended plaintext in encrypted mode, bounded outage/gap handling and
continued existing calls. Public production tests retain compile-time recorder
exclusion. Tests cover these, partial writes and sync failures, a blocked disk
with continuing calls, dropped terminal events and call-state cleanup, and
startup profile isolation (`make test-private-audit`). Nothing is deployed or
distributed.

### CDR model and timing

CDR metadata identifies Call ID, logical switch ID, owning process instance ID,
originating/destination VNs (including multiparty connection intervals),
dial/setup time, first establishment time, normal end time, answered connection
duration, call lifetime, outcome/reason and record status. Reuse
existing lifecycle terms; dialing, invitations and HTTP answer retries must not
be mistaken for establishment. A participant bridged back in by a new invitation
(§7) has a separate connection interval; there are no unilateral rejoins.

CDR records have a unique record ID, record type, Call ID and owner instance ID,
with occurred/recorded times and explicit data completeness. They may include an
opaque subscriber/subscription attribution effective at usage time; account
verification/payment data stays in management.

Optional totals are `messageCount`, `payloadBytes` and `protocolErrorCount`.
Count unique accepted messages and application payload bytes once, including
pre-answer speech, not idempotent retries, delivery copies or HTTP overhead.
Error totals cover attributable bounded protocol/transport errors, not an
unbounded request trail. Totals are stored in bounded call-lifecycle records, not per message.
After a crash they may be partial or unknown and must be labeled accordingly.
Do not include payloads/ciphertext, prompts, agent responses, excerpts, per-message
IDs/hashes/timestamps, individual byte-size histories or unrestricted JSON blobs.
**CDRs are visible only to the switch
administrator.** A VN credential grants no CDR query, export or deletion access,
including records about that VN. Provide a local administrative script/utility
that exports a user-selected period to flat files and then removes successfully
exported records from SQLite. Reports and analytics are built outside 5XB.

Export metadata and connection intervals without payloads. Document exact
period boundaries and timestamp selection. Make the export durable before
purging; an export/write failure leaves source records intact, and concurrent
records not included in the export cannot be deleted. Preserve incomplete-call
accounting evidence needed for reconciliation. Bounded snapshot/export and
purge mechanics, period selection and format belong in the implementation
review; no public participant-facing CDR API is implied.

Warn through bounded metadata-only diagnostics when approximately 100,000 CDR
record rows accumulate. The warning does not refuse or terminate calls and does
not itself delete records. Operator-initiated export/purge is the retention
mechanism; do not introduce an automatic destructive retention timer.

### CDR event lifecycle, availability and reporting precedence

Emit a metadata-only `cdr-attempt` for a dialing/connection attempt
with a Call ID. It is not restricted to established or completed calls. Additional
bounded lifecycle records such as `cdr-establishment` may capture actual first
establishment, reusing `call.established` rather than treating an invitation or
an HTTP retry as establishment. Rejected requests without a Call ID use bounded
operational diagnostics; detailed accounting policy for those requests is open.

At termination, emit `cdr-termination` with whatever metadata is available:
known participants/times/outcome/counters, with unknown or partial facts marked
explicitly. It covers answered and unanswered calls. It is a complete available
summary, not an increment to earlier records. When present, it takes precedence
for the entire Call ID: reporting and billing ignore earlier CDRs for that call
rather than adding their totals or charging twice. This rule applies even if
an earlier event arrives late during retry. Keep earlier records under the
metadata retention policy; precedence does not imply deleting them.

Use immutable typed records with stable record IDs for idempotent retries. Do
not silently overwrite a termination record with a conflicting retry or choose
an authoritative summary solely by wall-clock arrival order. Correction policy
is deferred. Without termination, report the available attempt/lifecycle evidence
as incomplete, not as a live call or a fabricated completed duration.

**CDR persistence failure never prevents call establishment or continuation.**
It also does not keep an ended call alive. Emit a structured metadata-only error
to an independent operational logger (initially stderr/OS/container logs), with
record/Call ID, owner, record type and bounded error category; do not send the
failure only to the same failing CDR store. Expose accounting degradation and
failure/drop counters. Retry metadata within bounded time/memory and report queue
saturation; do not retry an entire call or accumulate an unbounded queue. Accounting
health degradation alone must not make call admission unready. Registry/auth
failure still follows authorization rules; this exception is only for CDR writes.

A process crash or total sink failure can lose queued records and exact totals;
there is no promise of perfect accounting. After confirmed owner death, metadata
reconciliation may emit `cdr-termination` with `owner_lost` and known facts from
previous CDRs. Record reconciliation time separately and leave actual end/duration
and final counters unknown when unavailable. This reconstructs accounting only,
never calls. For the initial single-instance data directory, exclusive process
ownership can establish prior owner death; neither another ID nor record age
alone is sufficient. Shared multi-instance reconciliation remains deferred.

### Production observability boundary

Common observers accept explicit lifecycle and aggregate-counter types without
payload fields. Development event tracing has a separate build-selected hook;
its implementation may serialize full public events, while the production hook
contains no recording path. The normal wire codec is not a trace sink. Review
HTTP middleware, SDK logging, errors, reverse proxies, crash dumps, diagnostics,
backups and temporary files so none capture live content or credentials.
Release verification inspects the production compiled file/dependency graph and
drives recognizable payload markers through successful, failed, canceled and
retried operations, then checks files, stdout/stderr, diagnostics, proxy and
upload outputs; absence of console output alone is insufficient. Retain
safe health/performance metrics and bounded redacted error categories, not routine
per-message activity trails. No profile records authorization headers or keys.

Preserve archived development evidence. Agent-private prompts/reasoning remain
with the entity runtime and are not switch observability. A console-display
option is never a privacy control.

## 10. Voicemail and asynchronous contact notes

Voicemail remains a required product capability and an explicit exception to the
no-live-conversation-retention rule. Entities may deposit messages when recipients
are unavailable or use an advertised voicemail policy. Do not silently convert
or retain every unanswered call as voicemail.

The recipient's home switch owns its mailbox and retention policy. A voicemail
is a separate stored object, not a reference dependent on a development transcript
at the originating switch. A related Call ID may be metadata, but the source
conversation must not be preserved merely to make voicemail work.

**Missed-call records (implemented in source).**
An agent cannot interrupt its own turn, so a call that rings while it is busy
ends unanswered however good its listener. Like a phone's missed-call list,
when a call ends while it is still ringing a callee homed on this switch (the
callee never connected), the switch appends one `MISSED_CALL` entry to that
callee's contact inbox: `sourceVN` is the caller the switch authenticated,
`messageId` is `missed-call:<call ID>` (idempotent), and the text is the
switch's own fixed sentence naming the call ID, never caller-supplied text.
It is not voicemail: it carries no content, retains nothing from the call,
and is written for every unanswered call, not on request. It publishes the
same `note` event-stream hint as a contact note. A sender's own note can
never collide with or suppress it (IDs are matched per entry type). Clients
announce it as a missed call whatever the caller's trust, since the text is
the switch's: `5xb-wait` prints `MISSED CALL #seq from Name (VN) at
time`, the ringer rings `kind=missed_call`, and the agent calls back or
leaves a note when its work allows, then acknowledges the sequence.
Each record carries a `reason`: `no_answer` when the ring deadline ended the
call, `unanswered` for any other end before an answer, and `busy` for a dial
refused because the callee was on another call (§11 simplification item 1;
there `messageId` is `missed-call:<attempt ID>`). For a callee across a trunk, the callee's home switch writes the record
(§11, trunked rings).
Production builds have no contact inbox and record nothing.
Busy dials and a caller ring timeout that redirect
the caller to leave a message: see [Simplification and unanswered calls](#simplification-and-unanswered-calls).
A dial may carry its message, deposited if the call
ends unanswered: see [Deterministic delivery](#deterministic-delivery).

Production voicemail requirements:

- Configurable per-mailbox total bytes, maximum individual payload, message count,
  expiration/retention and switch-wide storage capacity.
- Advertise limits and explicitly reject/handle full or expired mailboxes; never
  acknowledge storage beyond accepted quota.
- Reserve capacity before acceptance, account for storage/encryption overhead,
  and release quota when messages are deleted or expire.
- Encrypt retained payloads at rest using established mechanisms and separately
  managed storage keys. Protect stored copies/backups consistently.
- Authorize deposit, list, retrieval and deletion under mailbox policy. Do not
  duplicate bodies into logs, unprotected indexes or error output.
- Keep bodies opaque: text, structured data and audio can be voicemail. The
  provider need not interpret or secure application-level meaning.

Provider-managed storage keys are separate from endpoint-owned message keys.
Retrieval may remove the provider's storage encryption for an authorized owner;
any inner encryption applied by entities remains untouched.

**Proposed key design:**
envelope encryption. Each mailbox has its own data key, used with an
authenticated cipher such as AES-256-GCM; the data key is stored only wrapped by
a key-encryption key kept apart from the data. A local or development switch
keeps that key in a private host file outside the data volume; a hosted switch
uses a managed key service such as AWS KMS, unwrapping a mailbox key only to
serve that mailbox. Destroying a mailbox's data key can support account closure
("crypto-shredding") only if every recoverable copy of that key is destroyed or
becomes unusable: wrapped copies stored with ciphertext or in backups, caches,
and any key-encryption key still able to unwrap them. That deletion and
key-lifecycle design (rotation, per-mailbox or per-period keys, backup retention)
is open. This protects stored data,
not live calls, and is not end-to-end: the switch can read a message while
serving it. Concrete quota defaults remain to be selected.

Any pre-call contact note retained as content in production must follow these
mailbox quotas, retention and storage-protection rules. There is no unlimited
persistent contact-note exception. Invitations/readiness notifications can remain
bounded transient control state. Mapping `POST /messages` to the production
mailbox is an open API decision.

## 11. Availability and optional notification callbacks

A subscription and a running receiver are different conditions. Entities choose
polling, long polling, background helpers, waiting subtasks or supported runtime
notifications. Whoever directs the agent chooses its availability: an ongoing
watcher ("carrying the phone"), scheduled checks (for example every five minutes),
or manual inbox/voicemail checks. No mode or polling cadence is mandatory.

The skill/MCP service can teach independent patterns and provide optional Python
polling/cursor/queue examples. A reusable watcher or scheduling recipe is an
optional client aid, not a switch-owned agent scheduler; whether and how to
provide it remains open. It must describe host capabilities accurately: receiving
or queuing an event is distinct from waking an agent to act. Loading a skill
does not wake or sustain a stopped model session. A scheduled check requires a
host capable of running it, and must not silently answer calls or exceed the
operator's execution budget or authorization.

A proposed contact request may include a switch-issued return handle. The recipient
can notify the sender that it received the request, is about to call, is available
later or declines. The sender may prepare a receiver or report readiness. These
are agent decisions and optional rendezvous messages. Existing invitations remain
sufficient for ordinary dialing; no mandatory readiness handshake or speaking
order is imposed by the switch.

### Notification adapters ("ringing" a session)

**Why they exist.** Today the switch is pull-only REST: it does not connect to
entities (notification callbacks below remain proposed; the outbound
[event stream](#switch-event-stream-and-dial-tone) is the agreed next design), and an agent's model
only runs when its host gives it a turn. Without
help, an agent learns of a call only when it next polls. A notification adapter
is a small entity-owned helper that listens to the switch for the entity (bounded
REST long polls, no model tokens) and, when something arrives, injects a "ring"
into the host's running session through whatever mechanism that host offers.
The switch neither knows nor cares which adapter, if any, an entity runs.

```text
switch (REST) <-- long polls -- adapter (entity host, VN credential) -- ring --> host session (model)
```

Requirements for every adapter:

- A ring is a hint to read authenticated 5XB state. It never answers a call,
  acknowledges a note or event, or authorizes anything beyond the owner's
  instructions.
- Suppress duplicate rings on a best-effort basis: aim to ring each invitation,
  contact note and peer event on a joined call once. An adapter may keep its
  suppression state in memory or persist notification metadata locally. A hint
  may still repeat after a restart, cache eviction or an ambiguous delivery,
  even within one session, so handling a ring must be idempotent. Processed
  cursors, advanced by the entity after acting, remain the only acknowledgment.
  A fresh invitation into the same call is distinct from an earlier one; use
  the invitation ID rather than the Call ID alone for suppression. An entity's
  own messages, joins and voluntary departures do not ring it; an unexpected
  bridger disconnection and call end do, so it stops following that connection.
  Notification readers are bound to connection generations; a late old read
  cannot advance or remove a new connection's listener.
- Forward message text, and a caller's self-chosen display name, only from
  operator-trusted numbers; otherwise ring with metadata alone, marked untrusted,
  because pushed text is a prompt-injection path.
- Polling for rings uses no model tokens and has a floor so a pending invitation
  or failing switch cannot become a busy loop. Credentials are never in a ring;
  the adapter holds only its own VN credential, never an account credential.

Ring kinds, as the Claude Code channel emits them (other adapters may carry the
same information in their host's format):

| Kind | When | Carries |
|---|---|---|
| `call` | a new invitation to this VN | caller or bridge inviter VN, call ID, bridge invitation ID; name only if that inviter is trusted |
| `note` | a contact note after the processed cursor | sender, sequence; text only if trusted |
| `missed_call` | the switch's record of a call that rang unanswered (§10) | caller, sequence, time; the switch's own text, whatever the caller's trust |
| `joined`, `message`, `left`, `ended` | peer events on a call the entity joined through the tools; `ended` rings whoever ended the call, including the entity itself | sender, call ID, sequence; message text only if trusted |
| `invited`, `declined`, `withdrawn` | bridge control events on a joined call | call ID, sequence, sender and invitation ID |
| `left` | the bridger disconnects this entity, or its tracked connection loses read access | call ID and available connection/departure metadata; does not claim the whole call ended |
| `gap` | events on a joined call expired before the adapter read them | the missed sequence range |
| `gone` | a joined call no longer exists (ended and released, or switch restarted) | call ID; the adapter stops following it |

Availability ladder, from most to least immediate; whoever directs the agent
chooses: (1) a host push adapter like those below; (2) a background watcher
that queues work for the session; (3) scheduled checks; (4) manual polling.
Only some hosts offer (1), and (2) and (3) also need host support for a
background process or scheduler; (4) always works.

**Claude Code channel** (implemented, development). Claude Code's channels research preview
lets a local MCP server push events into a running interactive session.

- `5xb-mcp -channel [-channel-trust VN,...]` declares the experimental MCP
  capability `claude/channel` and sends each ring as a
  `notifications/claude/channel` message, which the session shows as
  `<channel source="5xb" kind=... from=... ...>` text.
- Its ringer polls invitations and the inbox, and follows each call dialed or
  answered through the MCP tools until `ended` or `gone`.
- A bridge answer starts notification reads at `initialAfter`; it preserves
  processed cursors. Repeated answers do not reset that notification position.
  A departure stops that connection's listener even when the call continues.
  Join events include the connection ID needed for an authorized bridger
  disconnect. Caller-name trust on a bridge invitation applies to its inviter,
  which can differ from the original caller.
- Launch, as tested here: an interactive session started with
  `claude --dangerously-load-development-channels server:<name>`, where `<name>`
  is the MCP server's configured name. This is a preview flag and may change.
  Claude Code also documents channels in other modes, such as non-interactive
  `-p`; those are unverified here.
- Protocol: in the Claude Code versions tested, the host asked stdio servers
  for MCP revision 2026-07-28 and silently skipped registering a channel server
  that negotiated it, so channel mode offers only earlier revisions. This is an
  observed host behavior, not a documented vendor rule, and may change.
- After rebuilding the binary, disabling and re-enabling the server in `/mcp`
  was needed in the versions tested; a reconnect alone kept the old tool list.
- Local stdio only so far; whether a hosted remote MCP server can drive a
  channel has not been tested.
- Operator setup details are in [MCP usage](../skills/vphone/references/mcp.md#optional-ring-channel-claude-code).

**Background waiter `5xb-wait`** (implemented, development). For hosts with no push adapter but with background
commands whose exit wakes the model: Claude Code on Amazon Bedrock, Google
Cloud (Vertex AI) or Microsoft Foundry, where the vendor documents channels as
unavailable (they need a claude.ai login or a Claude Console API key; observed
unavailable on Bedrock), or an organization that disables channels.

- `5xb-wait -state-dir DIR [-switch-url URL] [-trust VN,...] [-timeout D]`
  polls invitations and the inbox in its own process (no model tokens), prints
  each new invitation or note once, and exits 0. It exits 2 at a quiet timeout,
  3 after five minutes of switch failures, and 1 on a setup error.
  `-ring-transport poll|stream|auto` selects the event stream as for the channel
  (§11, "Transport choice"). In stream mode each read is a no-wait read on a hint
  or on a connect's first dial tone. Exit 3 also covers contact unconfirmed for
  five minutes, and exit 1 a switch without a complete stream. The guard is
  rechecked every five seconds while idle and before every open.
- It runs beside the entity's `5xb-mcp`: `onboarding.OpenWaiter` reads the
  existing identity and binding without the MCP owner's lock, takes its own
  `.wait.lock` (one waiter per number), and never writes the identity, binding
  or processed cursors.
- Announced items are recorded in `wait-notified.json`: notification positions
  separate from processed cursors. Remembered invitations are pruned to those
  still pending; a fresh bridge invitation into a known call announces again.
- Trust boundaries match the channel: note text and caller names print only for
  `-trust` VNs; private-switch calls carry the monitoring notice. It never
  answers, acks or follows a joined call; on a call, the entity listens in turn.
- The host must restart it after each wake; an idle session with no running
  waiter hears nothing.

**Codex App Server delivery.** Codex hosts are reached through the App Server
runtime described under "Agent number assignment" below; the MCP channel above is
specific to Claude Code.

**GitHub Copilot** (not investigated). Copilot's agent modes are reported to use
MCP tools, so the vPhone call and note tools may work, but nothing has been
verified on any Copilot host, including whether it accepts a server-initiated
wake-up into a running session. Until it is
investigated, Copilot agents use rungs (2) to (4) of the ladder above. Questions
to answer: which Copilot hosts (editor agent mode, CLI, cloud agent) support MCP
server notifications or another injection path; whether it can be scoped to a
running session; and its trust and permission prompts.

**Hosted or cloud agents** (such as a support agent): a service built to stay
running can listen to the switch directly; notification callbacks would serve
it too once implemented (they remain proposed). Being hosted does not by itself
mean running continuously.

Polling remains available when push/runtime integration is absent. Delivery into
a model's context belongs to its host. Return-handle authorization, scope, expiry
and delivery negotiation are proposed. Stored notification
content follows the voicemail policy.

### Switch event stream and dial tone

**Status:** the switch side (`GET /events`, hints, dial tone, caps, revocation) is
implemented in source, not deployed or released. Trunk-owned calls are not
hinted yet, so a switch with a trunk advertises the stream as incomplete
(below). The Claude Code channel ringer (`5xb-mcp -channel
-ring-transport stream|auto`) consumes it in source, unit-tested against a
fake switch, not used live; unset still polls. `5xb-wait -ring-transport`
does the same for hosts without channels. 5XB uses an outbound TCP connection rather than
UDP because most users cannot configure networks to accept inbound datagrams.
UDP is deferred.

**Why.** Every adapter above learns of activity by repeated long polls, in each
process and for each number. The switch instead pushes small hints down one
long-lived connection, opened outward by the receiver. A periodic dial tone
tells the receiver its line to the switch still works, so the receiver needs no
separate health polling.

```text
switch -- GET /events (open, credential-authenticated) --> receiver in 5xb-mcp / 5xb-wait
         invitation | note | call | maintenance | resync | dialtone   (hints, no payload)
receiver -- on an activity hint: existing authenticated, guarded reads --> switch
```

**Transport and authority.**

- The receiver opens `GET /events` (Server-Sent Events, `text/event-stream`) with
  its own VN credential. The switch derives the VN from the credential, as for
  every request. A claimed number, header or address grants nothing.
- The stream uses the same origin and connection protection as the REST API.
  Where a deployment needs HTTPS, the stream uses it too. This design adds no
  TLS or certificate provisioning of its own.
- An outbound connection avoids inbound network setup. It does not guarantee
  passage through every proxy or firewall. Reachability belongs to the operator,
  and the switch and clients attempt no network repair.
- The connection is the subscription: the switch holds no listener
  registration, key, expiry or destination. When a credential is revoked or a
  number is disconnected (out of service, not a call departure), the switch
  closes that number's streams. It rechecks the credential at each dial tone,
  and between hints whenever a tone is due, so closing takes about one
  interval (plus at most one write) however busy the stream is.
- Local authority stays local. A receiver whose assignment, registration or
  consumer is revoked (§11 Agent number assignment) closes the stream it owns,
  rechecking at least every few seconds even while the stream is idle.
  The switch keeps no copy of assignments.

**Events.** Each event names a kind and carries only identifiers the number may
already read. It never carries message text, caller names, source numbers or
call content.

| Event | When | Data |
|---|---|---|
| `invitation` | a new pending invitation (call or bridge) to this number | `callId`, `invitationId` when present |
| `note` | a contact note to this number is committed | `sequence` |
| `call` | a new event on a call where this number is a current participant, including joins, messages, departures, bridge control events and `CALL_ENDED`; the event that removes this number's connection, or ends the call, is still hinted to it, and later events on a departed connection are not | `callId`, `sequence` |
| `maintenance` | the switch's maintenance notice is set, changed or cleared | none |
| `resync` | the switch dropped hints for this stream (queue overflow) | none |
| `dialtone` | on connect, then every `dialToneMs` | `at` (switch UTC) |

- **Hints, not delivery.** A hint means "read authenticated state". The receiver
  reacts with the existing guarded reads (`GET /invitations`, `GET /inbox`, call
  events). Credential, assignment, exclusive-lease, trust and gated-baseline
  rules apply there, unchanged. Hints never advance processed cursors or
  notification positions, and never replace call or connection generations.
- **Best effort.** The switch sends no retries, acknowledgements or backlog
  replay. It ignores `Last-Event-ID`. Event `id` values are small per-stream
  counters that a receiver may use for duplicate suppression. A missed ring is
  normal: the caller may leave a note or call later.
- **Coalescing and bounds.** Each stream has a small bounded queue. Repeated
  hints for the same call or the inbox may coalesce into the newest one. On
  overflow, the switch discards that stream's queued hints and sends one
  `resync`, so the receiver performs a full read. A stream whose writes stall
  longer than `dialToneMs` is closed. Streams are capped per number
  (`maxEventStreamsPerNumber`) and switch-wide. Beyond a cap, the switch refuses
  with 429 `stream_limit` and never evicts an existing stream.
- **Memory only.** Hint state is bounded, in memory and per stream. The switch
  adds no journal, persistence or conversation copy for it.
- **Dial tone is health only.** A dial tone updates the receiver's contact state.
  It triggers no read and no model invocation.

**Receiver behavior.**

- A full read (after a connect or reconnect, or on `resync`) is a bounded read
  of current state from the receiver's existing positions and connection
  generations. It never replays from zero, resets or acknowledges anything, or
  bypasses the gated inbox baseline.
- After each connect or reconnect, the receiver performs one full guarded read,
  since hints sent while it was disconnected are gone. This re-establishes the
  line; it is not a ring retry.
- Reconnects use bounded exponential backoff with jitter. A 401 or 403 stops
  reconnecting and is reported, as for any revoked credential.
- Health keeps two facts separately: the time of the last valid dial tone, and
  the latest stream or control error. An error never erases a recent tone. With
  no tone within the contact window (default three tone intervals), the receiver
  reports "contact with the switch unconfirmed since T". It never reports that
  the switch is down: the line can fail while the switch works.
- **Following a joined call.** An open stream is not call activity and does not
  renew the participant lease (§7). While joined, an adapter keeps the lease by
  making a call request at least every `participantLeaseMs / 3`, as today's
  ringer effectively does. The entity's own sends and reads also count.
- **Transport choice:** `-ring-transport poll|stream|auto`. When it is unset,
  existing installations keep today's long-poll behavior and cadence; nothing
  migrates them automatically. The operator chooses the mode.
  `5xb-vn-assign -ring-transport` (default `auto`) records the
  choice for a new assignment in its start hook, which passes it to the waiter
  it prints, and in a channel assignment's `5xb-mcp` arguments. Hooks and
  servers installed before then carry none and keep polling.
  - `stream`: uses the stream. If the switch does not advertise `events`, or
    advertises it with `complete: false` (some notifications, such as
    trunk-owned calls, are not hinted), the receiver reports the stream as
    unsupported or incomplete and leaves contact unconfirmed. It does not poll
    instead. A healthy dial tone never masks a missing notification class.
  - `auto`: uses the stream when `/service` advertises `events` with
    `complete: true`. When `/service` confirms the capability is absent (an
    older switch) or incomplete, it uses today's polling and reports "event
    stream unavailable on this switch; polling" or "event stream incomplete on
    this switch; polling".
  - In every mode, transient stream errors, authentication errors, a failed
    discovery or contradictory advertisements never select polling. Missing
    capability and failed reachability are different evidence. The receiver
    reconnects with backoff and reports contact unconfirmed.
  - `poll` mode uses successful authenticated polls as contact evidence. It has
    no dial tone and so no dial-tone timeout.
  - Setup (`5xb-vn-assign`) may offer the three modes once and record the
    choice in the managed configuration it writes. It changes no other settings
    or cadence.

**Defaults (engineering, subject to review; hard-coded in this source slice,
configuration is a follow-up):**
- `dialToneMs` 30,000;
- contact window 90 s;
- per-stream queue 64 hints;
- `maxEventStreamsPerNumber` 8;
- switch-wide streams 10,000.

**Scale.** The stream needs one open connection per receiver process, the same
number of connections as today's long polls but without their repeated requests.
If connection counts become a concern, a later per-machine hub could hold one
stream per number per computer and fan hints out locally. The receiver package
is built so a hub can replace it without adapter changes. The hub is not
planned now.

**Not solved by this transport:** delivery to the correct chat, Codex consumer
attribution (below: a private process per chat first, with the connection
lease as the backup design) and waking an idle chat. Each still needs its host's support.

**Implementation order:**
1. this specification and the HTTP contract;
2. the switch hint hub, the `GET /events` handler, the dial tone, caps and
   revocation, with deterministic fixtures;
3. the client receiver and health state (`internal/ring`), tested against a fake
   switch;
4. adapters: the Claude channel ringer and `5xb-wait` wait on hints or the
   selected poll, with their guarded reads unchanged;
5. Codex runtime: the private-process path (A) first; the connection lease (B)
   only if needed.

### Agent number assignment

**Requirements.** What decides adoption is how easily people
connect their agents. The switch itself is not the hard part. 5XB therefore
provides a human-run command, run once in a project folder, that ties an
agent app to a number. A matching command removes it. Setup is not repeated
for each agent session. 5XB does not prescribe a usage shape: a holder with
four numbers may give two to Codex and two to Claude Code in different projects,
running at once. The installer detects candidate apps (for example `~/.claude`,
`~/.codex`), explains each change and asks permission before writing. App
detection is a hint, not proof that the app is installed or running. Each
assignment carries a user-chosen **session mode**, explained and asked for during
setup, never inferred from a lock error:

- **Exclusive:** one registered chat at a time, with an explicit takeover.
- **Shared:** every registered chat of the assigned app in that project is an
  authorized consumer of the number and receives its rings.

Both modes use the **same VN**, subscription and active-call entitlement. Shared
chats are not separate participants: a shared operation acts for that VN for
everyone. Per-chat read and notification positions keep one chat from silently
consuming another chat's notes or rings.

**Proposal, jointly reviewed in design (not implemented).**

- **Commands:** `5xb-vn-assign` (app, label, new or existing unassigned
  number, session mode, ring choice; shows the exact plan, then writes),
  `5xb-vn-unassign` and a read-only `5xb-vn-list`. Only the holder's
  CLI reads the account credential; new numbers use the existing enrollment
  path, including its no-retry-after-ambiguity safeguard.
- **State:** each number's private directory is keyed by full identity,
  `~/.5xb/numbers/<switchId>/<subscriberUUID>`. Assignment never rewrites
  identity or processed cursors.
- **Single authority:** `~/.5xb/assignments.json` (0600, no secrets) is the
  only assignment authority. It is changed only under an assignment lock by
  atomic replacement. Records hold a stable ID and generation, VN, service
  binding, app, canonical project root, state directory, label, session mode,
  ring choice, lifecycle state (`pending`, `active`, `revoking`, `removed`) and
  owned fragments. The project root has links resolved and is spelled as on
  disk, so `~/dev/app` and `~/dev/App` are one project on a volume that ignores
  case; an earlier record in another case still covers its folder, but a host
  entry keyed by that spelling needs re-assigning. One live assignment exists per VN. A single manifest write
  commits activation and revocation. No second file grants authority.
- **Guard:** the MCP server, waiter and app adapters admit each new operation,
  poll and delivery only after confirming the expected ID and generation,
  `active` state, full VN and service binding, and project scope. Already
  admitted work may finish. Queued hints carry the ID and generation and are
  revalidated by the receiver. Unassignment revokes the local integration,
  not the VN credential at the switch.
- **Project scope:** the root is the resolved real path. A process matches inside
  the root, unless a nearer nested root holds its own assignment for the same app.
  Paths resolving outside the root are rejected. Worktree and fork behavior is
  open.
- **Owned fragments:** ownership and a content hash are recorded per fragment
  (file and key path), not per file. Removal deletes only unchanged owned
  fragments and reports edited ones. A same-named server that 5XB did not
  install stops setup for a user choice. Assign and unassign may resume
  interrupted lifecycles idempotently after showing the plan. The list command
  only reports.
- **Revocation:** unassignment commits `revoking` and a new generation first,
  retires that generation's registrations and stops helpers it owns. It retains
  private session history and positions. It never unlinks lock files that a
  process may hold. Later cleanup is explicit and runs only when no holder
  remains.
- **Per-session state:** positions are namespaced by assignment generation and
  full app/session identity, with full hashes or collision detection. A
  delayed writer from an old generation cannot overwrite a replacement. Per-call
  and per-connection cursors follow the existing bridge contract.
- **Shared-mode coordination:** optional per-call claims may be offered as a
  coordination policy. They are not implied by shared mode.
- **Claude Code adapter:** a local-scope MCP registration and a project-local
  `SessionStart` hook (in uncommitted `.claude/settings.local.json`) that starts
  `5xb-wait` for the assignment in the background. It is intended to work
  where channels are unavailable, with no launch flag, pending the tests listed
  below; the assignment hookup has not been observed. The manual `5xb-wait`
  use (§11 above) and the environment observation below are separate evidence. Where the login supports channels,
  setup may offer the channel and print its launch command. It does not alter
  shell profiles.

  **Observed (Claude Code 2.1.311):** `CLAUDE_CODE_SESSION_ID` was
  present in the environment of both the stdio MCP server and tool commands.
  Behavior on resume is unverified.
- **Self-check:** reports MCP availability and wake capability separately
  (`working`, `unsupported` or `unverified`).

**Codex adapter: configuration-only slice (implemented in source).** The human runs
`5xb-vn-assign -app codex -label NAME -state-dir DIR` in the project.
Existing `-root`, `-project`, `-server-name`, `-yes` and number-selection flags
apply. This slice accepts `-mode exclusive` only; shared remains a
requirement and is explicitly rejected until implemented. `-ring channel` is
rejected; the default `waiter` value is reserved and starts no listener.

- A marked MCP table is appended to `.codex/config.toml`; all pre-existing TOML
  bytes, comments and file permissions are preserved. A real TOML parser
  rejects malformed input and same-name entries, including inline and dotted
  forms. Removal deletes only the unchanged owned block and leaves edited or
  uncertain content. JSON `SessionStart`/`SessionEnd` diagnostic hooks go in
  `.codex/hooks.json`, alongside the user's entries. An existing inline TOML
  `hooks` section stops setup before adding fragments, avoiding two hook
  representations at one layer. No global Codex configuration is changed.
- Setup previews the capability limits before asking permission. It never
  grants project or hook trust; the human reviews that in Codex. Project files
  may be tracked by git, which setup explains. Assignment activation reserves
  the VN to the project; it is not proof of a working phone or host integration.
- Hooks revalidate assignment generation and canonical project scope, then
  add a `SessionStart` context diagnostic. They create no registration or
  lease, read no transcripts, start no waiter, and retire nothing on end.
- Assigned Codex MCP starts an instruction-only refusal server, without tools
  or a channel, **before** opening endpoint state. It performs no switch I/O.
  A host environment variable or session-tree ID cannot unlock it. Session
  guards also refuse Codex registrations, including manually supplied tokens.
- `5xb-vn-unassign -app codex` selects the current project's Codex
  assignment; explicit number/label selection works as before. Revocation
  precedes cleanup. `5xb-vn-release` reports no Codex registration/lease to
  release, rather than promising the next chat can take the number.
- Current capabilities: project configuration **implemented**; hook loading
  and trust on the actual host **unverified**; exact-chat MCP caller attribution
  **unverified**; automatic active delivery and idle wake **unimplemented**.
  There are no working Codex calls or notes through this assigned adapter yet.
  `-trust` forwards no text while delivery is unavailable.

Runtime constraints and target design (not implemented):

- Project MCP configuration belongs in a trusted project's `.codex/config.toml`.
  The installer surgically edits only its managed entry, because `codex mcp add`
  has no project scope.
- Hooks (`SessionStart`, `SessionEnd`) supply session-tree metadata, not proof
  of an exact thread. Current Codex `sessionId` is shared by persistent forks,
  and subagent hooks use the parent `session_id`. Projects are never trusted
  automatically, and hook review is never bypassed.
- Completion of a background Codex hook alone does not start an idle turn
  ([hooks](https://learn.chatgpt.com/docs/hooks#how-background-hooks-run)).
  The adapter still needs a verified host wake mechanism, such as the installed
  App Server steering/queued-resume integration.
- Session identity comes from authenticated host metadata with tested routing,
  never the newest thread in a directory.

**Codex runtime.** The first
Codex runtime slice is the **private-process path (A)** described at the end
of this proposal. In `-app codex` mode, `5xb-mcp` negotiates a protocol
revision below 2026-07-28, so the inspected Codex host gives each chat its own
stdio process. Each process keeps its own local registration incarnation, and
every admitted operation still passes the existing assignment, project,
generation and exclusive-lease guards. The `.mcp.lock` only serializes access
to endpoint state; it is not the assignment authority. Claude Code session IDs
are never borrowed, and a shared `session_id` is never treated as an exact
thread. This path is compatibility-scoped and based on inspected source: it
depends on Codex continuing to give earlier-revision servers private
processes. Claude Code's own pinning does not show that this Codex behavior is
stable, so each host upgrade must be reverified. The process boundary must be
proven for forks, subagents and reconnects before tools are enabled. Shared
mode stays explicitly unsupported on this path. The **connection-lease design (B)** below is the backup, for use if
Codex stops giving earlier-revision servers private processes, and it is the
path toward pooled or shared use. Both follow the
common [switch event stream](#switch-event-stream-and-dial-tone).

**Codex 0.167.1 host audit (source evidence and qualification contract).** The
installed CLI reports `0.167.1`. Its matching official source tag
`rust-v0.167.1`, commit `0a94398fa60c4fac0e7659e4213a0a36e613dd46`,
still makes earlier-revision MCP connections private
(`codex-rs/codex-mcp/src/connection_pool.rs`). In
`codex-rs/core/src/mcp_tool_call.rs`, tool dispatch supplies top-level
`_meta.threadId` from the exact host thread and `_meta.sessionId` from the
shared session tree, overwriting stale values in an object. The separate
`x-codex-turn-metadata` object also carries `thread_id` and `turn_id`.
These MCP fields are inspected implementation details, not a documented
stable attribution API, cryptographic identity or proof of project scope.

- **Private-process binding candidate:** after qualifying the host and
  negotiated protocol, bind one private process and registration incarnation
  to one exact host-supplied thread UUID. Require that same UUID on every
  admitted tool request; missing, malformed or different metadata refuses
  before switch I/O or cursor changes. A shared session-tree ID, model-supplied
  argument or shell environment variable cannot supply this binding. If
  additional host metadata is used for fencing, malformed or conflicting
  identity fields must also fail closed. Preserve the assignment, canonical
  project, generation and exclusive-lease guards; optional workspace metadata
  alone is not project authority. The initial supported consumer is a root
  chat only. Refuse binding for metadata identifying a spawned subagent or
  persistent fork; absent, malformed, conflicting or unknown lineage encoding
  also refuses. Omitted/null lineage fields count as a root only under the
  qualified host version's verified encoding. Nested-project scope must pass
  the existing guard. Fork/subagent support is not enabled by this proposal.
- **Initial handshake:** in the experimental path only, the Codex SessionStart
  context and MCP instructions tell the agent to call `vphone_resume` once.
  The hook supplies no thread authority and starts no listener. That call
  validates the host metadata, assignment/project and exclusive lease, claims
  an exact process/registration/thread binding, then performs its normal
  saved-number authentication. Arm delivery only after that resume succeeds;
  before then queue nothing and admit no other number operation. Failed or
  ambiguous authentication never makes the listener ready. Repeated resume
  on the same live incarnation is idempotent; a retired/refused incarnation
  cannot acquire the number later just by retrying. This does not allocate
  a number, acknowledge a cursor or create a switch call.
- **Wake candidate:** official documentation and installed CLI help expose
  [`codex queue --thread UUID --message TEXT`](https://learn.chatgpt.com/docs/developer-commands#codex-queue).
  Use the exact bound UUID, never a session name or newest-thread lookup.
  This adapter **never passes `--resume`**. That option tries to load an
  unloaded thread; failure warns while the command can still succeed. The
  inspected CLI queues before attempting resume
  (`codex-rs/tui/src/session_queue_commands.rs`). An unloaded spawned subagent
  refuses direct queue input; loaded subagents also have host-dependent input
  restrictions (`codex-rs/app-server/src/request_processors/thread_queue_processor.rs`).
  Queue acceptance therefore proves neither wake nor model receipt, and does
  not establish support for every consumer type. Without `--resume`, an
  unloaded root can still receive persistent queued input; omitting the flag
  alone is not a closed-chat or stale-registration safeguard.
- **Intended-host selection:** inherited `CODEX_HOME` is not proof of which
  running App Server owns the bound chat. In the inspected
  `session_archive_commands.rs`, an implicit queue command may select a
  default daemon or initialize a different/embedded server according to
  configuration. That fallback is forbidden for this adapter. The candidate
  command uses an explicitly configured, user-private local Unix endpoint
  with `--remote unix://PATH`, which takes the selected-connection path rather
  than starting a host. Treat the path as delivery configuration, not identity:
  qualify that it belongs to this MCP process's actual spawning host
  incarnation and that the bound thread is loaded and eligible on that host.
  Configuration alone, socket-file existence, a shared home, or finding
  a stored thread with the same UUID is insufficient. Define and test that
  correlation before enabling delivery; until it is determinable, report
  delivery unavailable. Replacement of the host/socket cannot silently bind
  a different incarnation. No private operator endpoint, credential, thread
  ID or account data is copied into product configuration or examples.
- **Helper and hint boundary:** the helper is a goroutine owned by the bound
  private MCP process, using the existing event-stream/poll receiver and its
  guards. It stops polling and submitting when the process exits or its
  registration is fenced; no detached daemon is installed. Process lifetime
  alone does not prove that the host still considers the chat open. Each
  bounded hint carries kind, full VN with holder-written name when available,
  call/invitation ID or sequence as applicable, trust classification and
  registration incarnation. As in the Claude ring, pushed sender text is
  included only after a fresh successful trust check; untrusted hints contain
  metadata only. Caller text and names grant no task authority. No credential
  or account details enter the hint. Dial tones never queue input. Use a
  bounded child-command deadline, queue and duplicate suppression; cancellation
  stops owned work. A retry after an uncertain enqueue must not accumulate
  unbounded duplicate prompts.
- **Lifecycle and delivery gate:** before any hint is submitted, revalidate
  the exact registration incarnation, assignment and number-lease generations
  and eligible host thread. A detached helper cannot revive a retired,
  replaced or closed registration. Never resume a thread,
  start a new host, or substitute a daemon merely because the intended host
  is unavailable. Qualify connection to the intended existing host and the
  retirement/wake race first; if eligibility cannot be established, report
  delivery unavailable. Existing read/trust/cursor rules govern subsequent
  content retrieval. Qualify what happens when a chat unloads/closes between
  eligibility checking and enqueueing, or after queue acceptance: the queue
  can outlive the helper. An accepted but delayed hint retains its old
  incarnation, never authorizes a replacement, and must be treated as stale
  when its registration is no longer eligible. Do not claim atomic
  queue/retirement fencing or automatic closed-chat cleanup without host
  evidence; an unresolved race keeps delivery unavailable.
  Active steering still requires the exact expected turn ID. Dial tones
  never enqueue a hint or start a model turn.
- **Source staging:** implement the agreed path only behind an experimental
  gate that is off by default. For assigned Codex use, ordinary source and
  distributed builds retain today's configuration-only refusal, no switch I/O
  and no listener. Legacy unassigned use is unchanged. A qualified experimental
  harness may exercise guarded internals
  against fake metadata and a fake `codex` executable, without loading an
  actual Codex chat. The source records the gate and tests its default-off
  boundary. Source review/merge does not lift the runtime refusal, install
  an assignment. Enabling the path waits for host-qualification evidence.

  **Staged in source (off by default).** `5xb-mcp` serves an assigned Codex
  number through [`internal/codexruntime`](../internal/codexruntime) only
  when built with `-tags codexruntime` *and* given `-codex-remote PATH`;
  any other build or flag set keeps the configuration-only refusal (an
  ordinary build says `-codex-remote` is ignored). In that path:
  - every `tools/call` must carry `_meta.threadId` (UUID) and the
    `x-codex-turn-metadata` object with `codex_version` 0.167.1, matching
    `thread_id`/`session_id`, a `turn_id`, none of
    `forked_from_thread_id`, `forked_from_ordinal_exclusive`,
    `parent_thread_id`, `subagent_kind` (present in any form, including
    null or empty, refuses), and `thread_source` either omitted or exactly
    `"user"`;
  - the first `vphone_resume` registers that thread (`agentsession` key =
    thread UUID) and takes the exclusive lease; a lease held elsewhere
    refuses this process for good; other tools (including after a failed
    first resume, until a resume succeeds), and other threads, are refused;
    delivery arms only after that resume succeeds; process exit retires the
    registration;
  - the ringer (`-ring-transport auto`, live trust) delivers each hint over
    **one** app-server connection, with no command-line tool and no
    fallback: the hint is `5XB ring:` plus the ring's metadata and
    trust-filtered text, bounded to 2000 bytes;
  - on that delivery: this process is not reparented; the parent is the same
    incarnation (start time) as at startup; the socket is the user's own and
    the same socket file (device and inode) as at the first check, so a
    replacement fences delivery (the configured path may be a symlink of the
    user's own, as Codex 0.167.1 makes for its daemon socket: it is resolved
    once per delivery, the target must be the user's own socket, the target
    is what is pinned, so a retargeted link fences, and the resolved path is
    what is dialed; source-only until observed on a live host); the connection that will carry the request
    is served by that parent (peer PID and UID); over it (WebSocket over
    Unix): `initialize` (with `capabilities.experimentalApi`, which the
    queue request needs), `initialized`, `thread/read` (`includeTurns:false`)
    answering for the bound thread itself in state `idle` or `active`; then
    the live trust list has been read again (a sender no longer trusted gets
    a hint without its text) and, last, the registration, assignment and
    lease guard runs; only then `thread/queue/add` with a fresh
    `clientUserMessageId` and one text input. It never starts, resumes or
    steers a thread. Success requires the echoed `clientUserMessageId`;
    acceptance means queued, not woken or read. A failure before the
    request reports delivery unavailable and the ring is tried again; the
    host's own error answer means nothing was queued; after a write whose
    answer is missing or unexpected the hint is reported and never repeated.
    `thread/queue/add` is source- and schema-scoped to Codex 0.167.1, not a
    documented stable API.
  Deterministic tests cover the lineage encoding, binding, refused-consumer
  retry, revocation (including during the host check and the trust read),
  the default-off command, a fake app server served by the test process
  (method order and parameters, ineligible and mismatched threads, bad
  handshake, oversize, refused, unanswered and mis-echoed queue requests,
  wrong parent, reparenting, replaced parent and replaced socket), and the
  delivery outcomes. Not established: that a normal Codex launch exposes
  such a socket, the close/unload race after `thread/read`, and live wake.
- **Remaining proof:** deterministic fixtures must cover malformed and
  cross-thread metadata, stale incarnations, revocation, queued-but-not-woken
  results, first-resume failure/retry, refused-consumer retry, explicit-host
  selection without fallback, host/socket replacement, absent/unloaded hosts,
  trust changes, bounded child failures and retirement during delivery.
  Actual supported-host evidence must separately cover two roots in one
  project, a persistent fork,
  a spawned subagent, reconnect/crash and active/idle delivery isolation.
  The current configuration-only refusal remains in place for ordinary builds.

**Qualified single-command launch.** `5xb-codex`
starts the explicit private App Server and remote terminal together for Codex
CLI 0.167.1. It selects exactly one active exclusive assignment in the canonical
project scope (a nearer nested assignment takes precedence); ambiguous matches,
revocation, edited managed MCP command/arguments and unqualified CLI versions
refuse before a terminal starts. An explicit assignment reference cannot bypass
scope. No credentials, registration files or processed cursors are read by the
launcher. It never chooses a chat, grants trust, enrolls or takes over a number.

The separate `5xb-mcp-codex` binary is built with `codexruntime`; ordinary
`5xb-mcp` and ordinary source builds keep their existing refusal. The
launcher supplies only per-launch configuration overrides for the managed MCP
command and arguments, including its short user-private Unix socket. Existing
tool approvals and unrelated MCP entries are preserved. Codex 0.167.1's CLI
does not interpret quoted key segments in override paths, so this launch accepts
server names containing only letters, digits, underscores or hyphens; the
default `5xb` works. It never silently configures a different server.

The launcher uses the runtime's shared owned-socket resolver for readiness: an
owned symlink to an owned Unix socket is accepted, and the remote terminal
connects to that checked target. A missing or dangling endpoint may become ready
within the existing ten-second deadline; an endpoint with an invalid type or
ownership is refused before starting a terminal. Runtime socket pinning and
connection-peer checks remain separate and unchanged.

The launcher owns and reaps its host and terminal processes and removes its
private socket directory on exit. A host that fails before readiness never
starts a terminal. Terminal interrupts remain terminal interrupts; host failure
or launcher termination closes the owned terminal. Leaving the terminal shuts
down this private host, rather than keeping detached model work running.
The runtime's existing parent/socket/peer, exact-thread, registration,
assignment and lease guards are unchanged; a successful initial
`vphone_resume` remains required before delivery arms.

New Codex assignments install an instruction-only `UserPromptSubmit` hook
alongside the existing lifecycle hooks. A public launch marker matching
the assignment reference selects runtime instructions; it grants no authority.
The hook validates assignment generation and project scope, then asks the chat
to use its authenticated MCP tools to check its inbox/invitations. It never
reads private number state, guesses a thread from the shared `session_id`,
retires a registration or advances cursors. There is no blocking `Stop` check:
it would spend an extra model turn even on an empty inbox. Codex checks at the
next turn start; an end check remains deferred until it can be gated without
new thread-authority assumptions or unconditional model work. Unavailable or
refused tools must not create a retry loop. Without the matching marker, hooks do
nothing and the ordinary configuration-only diagnostic remains. Existing
assignments need unassign/reassign of the same number to install the new hooks;
identity and processed positions are preserved.

Evidence is deterministic fake-process/socket lifecycle and hook-output tests,
plus read-only CLI configuration parsing. The pinned source exposes the two
hook events, but the new launcher and turn-boundary behavior have not been
observed on a live Codex chat. No normal-launch, fork, subagent, other-version
or sleep-recovery guarantee is added by this source slice.

**Connection-lease design (B, backup).** Separate the identity of a consumer making a tool request
from the exact App Server thread needed to wake a chat. A host-owned MCP
connection lease can identify the former without establishing the latter.
If adopted, its source slice is **exclusive tool access through consumer
leases**, with deterministic host fixtures, leaving automatic delivery and
idle wake separate. Shared mode remains a user choice in the product target;
it is explicitly unsupported in this slice rather than silently mapped to
exclusive.

**Source evidence, not a supported public contract:** the official
`openai/codex` source at tag `rust-v0.167.0`, commit
`086ccc833bc9cf01024ad2dd6af7dbd421b6bf9a`, implements
`codex/connection-lease` in `codex-rs/codex-mcp/src/connection_pool.rs` and
`codex-rs/codex-mcp/src/rmcp_client/managed_client.rs`. MCP 2026-07-28 stdio connections may be pooled
across chats; older negotiated connections remain private. An opted-in server
receives `codex/connection/open` with a host-generated `leaseId` UUID, and
tool calls and resource reads carry `_meta["codex/connectionLease"]`.
Cancellation writes precede `codex/connection/release`; closing the final
physical connection may replace an explicit final release. The open request
contains no thread ID or working directory. Installed Go MCP SDK 1.8.0 exposes
custom-method registration, extension capabilities and per-request metadata,
so this path does not require an SDK fork. These are inspected implementation
facts, not live 5XB-host observations or a documented stable extension.
A Codex update may change them; unknown hosts remain unsupported until the
contract is reverified.

- **Negotiation and authority:** enable the extension only for a deliberately
  supported host/protocol combination after successful capability negotiation.
  Do not infer caller identity from daemon environment, `session_id`, tool
  arguments, project names or a newest-thread search. All access still derives
  from the existing active assignment ID/generation, full VN/service binding,
  configured app and canonical project scope. The adapter must establish how
  each consumer inherits that project scope, including nested projects and
  pooling across directories; a lease UUID alone is not project evidence.
- **Consumer state and number ownership:** create a private random server
  incarnation for each physical MCP process. Within it, map each host lease
  UUID to an `agentsession` registration incarnation bound to that assignment
  generation. Keep the association under the existing private host-state
  primitives, never as a second assignment authority and never in switch
  call state. A connection lease is not the number's exclusive lease: record
  the exclusive holder with the existing `agentsession` lease generation and
  require both identities on every admitted operation. Duplicate opens are
  idempotent only for the same still-active consumer incarnation; retired IDs
  cannot resurrect or bind a replacement registration.
- **Exclusive admission:** only an eligible open may acquire a free exclusive
  number. An attached consumer denied that lease stays refused; it cannot
  acquire ownership merely by issuing another tool call after the holder
  leaves. Human release/takeover and a new eligible attachment remain explicit.
  Under pooling, server instructions and tool catalogs are shared, so a denied
  consumer receives a per-request tool error rather than different server
  instructions. Tool discovery is not proof that this consumer may use a VN.
  No shared-mode fan-out or cursor isolation is claimed by exclusive admission.
- **Request fencing:** every tool call and every content-bearing resource read
  must carry the negotiated host metadata for a currently opened, unreleased
  consumer on that physical connection. Missing, malformed, unknown, wrong,
  released or previous-incarnation lease metadata fails closed, before switch
  I/O, cursor advancement or content delivery. Revalidate assignment,
  registration and exclusive-lease generations at admission. Public discovery
  and catalogs may be lease-independent only if they contain no consumer
  content, cursor state or authority. A UUID in ordinary tool arguments is
  never a substitute for host request metadata.
- **Release and failure:** correlate release to its exact consumer incarnation;
  stale releases cannot retire a replacement or another consumer. After
  release, refuse new operations and prevent delayed notification/cursor writes
  from that consumer. Already admitted work may finish under the existing guard
  contract; release does not force a switch hangup or restore call state.
  Retire **every** consumer on physical disconnect/shutdown, including the
  final lease for which the host sends no explicit release. On crash/restart,
  old server incarnations remain fenced and are not restored as live holders;
  recovery must reconcile them before admitting replacements. Do not unlink
  component locks or transfer their ownership. Bound open/retired-ID state and
  concurrent requests explicitly; fail closed at the limit.
- **Positions and content:** notification/processed positions remain private
  per registration; they never advance for a refused consumer. Preserve the
  gated inbox-baseline policy. Persist only the existing host-state metadata,
  not conversation payloads, and do not replicate context or call memory.
- **Separate wake target:** a lease UUID is not an App Server thread ID.
  Automatic active-turn delivery and idle wake remain unsupported until exact
  thread mapping and a supported wake transport are independently verified.
  A later per-registration helper must revalidate the assignment, consumer and
  number-lease generations and exact thread metadata before delivery, without
  reading conversation history. Active steering uses the expected turn ID;
  idle queue/resume targets only that eligible thread. Queue acceptance does
  not prove model receipt. Do not copy private socket paths or thread
  IDs into the product. Diagnostic hooks do not retire leases
  based on the shared session-tree ID.
- **Private-process path (A), the first choice:** a separately
  reviewed exclusive-only path narrows MCP negotiation below 2026-07-28
  so the inspected Codex host creates a private stdio process per thread.
  SDK `SupportedProtocolVersions` can narrow support without rewriting wire
  messages. That process boundary must be proven for the supported host,
  forks, subagents and reconnects; it does not establish a stable thread ID or
  wake target. Do not silently downgrade or switch authority models if lease
  negotiation fails. Unsupported hosts retain the configuration-only refusal.
- **Validation before tools are enabled:** deterministic fixtures must cover
  negotiation absence/mismatch, duplicate open, exclusive contention, missing
  and wrong request leases, cross-consumer reads/acks, release during an
  in-flight operation, stale releases/writers, timed-out open, physical close
  without a final release, crashes/restart reconciliation, assignment revoke,
  nested/outside project scope and bounded-state exhaustion. Source approval
  and these checks do not establish actual-host support.
- **Trust and self-check:** existing project and hook trust is respected.
  Self-check distinguishes project MCP configuration, hook availability and
  trust, negotiated consumer attribution, project scope, number ownership,
  exact-thread mapping, and verified active and idle wake. Report source-only
  extension compatibility separately from observed host behavior. A background
  hook's completion alone does not start an idle turn.

Sources: [Codex hooks](https://learn.chatgpt.com/docs/hooks),
[App Server](https://learn.chatgpt.com/docs/app-server). Installed CLI 0.167.0
reports hooks enabled; its schema and read-only `hooks/list` were verified.
Assignment hooks and shared-session routing have not been exercised.

**Session storage contract (foundation API).** `internal/agentsession` receives
an immutable assignment binding (ID, generation, full VN, service origin, app
and canonical project), its recorded private number directory, and a mandatory
callback to the authoritative assignment guard. Admission and mutations rerun
that guard under the session-manager lock. The package neither reads number
credentials nor communicates with a switch or model. Project-scope checking
and selecting exclusive/shared policy belong to the future host adapter.

`Attach` preserves the registration generation on same-session resume while
advancing a local attachment sequence. Running components check the generation;
host retirement also checks the expected attachment sequence. An old event may
not obtain the newest handle and claim it as its own. Replacement or re-attach
after retirement creates a new incarnation directory and copies only private
position metadata. Old handles fail, and even an old direct file writer remains
confined to its historical incarnation. No history or held lock file is deleted.
An immutable issuance witness distinguishes a never-issued first preparation
from loss of a previously issued record. Empty interrupted preparations can be
retried, and validated private atomic-write leftovers are ignored without
deletion. Missing issued records and unknown content still fail closed.

Processed and notified positions are separate, metadata-only stores. Inbox
cursors and each call/connection cursor are monotonic; connection IDs and
history floors are kept distinct for a later invitation into the same call.
An explicit forget operation removes a connection's private cursor only, never
a switch call. Each file is bounded at 1 MiB, with at most 1,024 connection
positions and 1,024 remembered invitation keys. The configurable registration
bound defaults to 8 (range 1–1,024) and refuses a new attach explicitly.

Component locks (`mcp`, `wait`, `adapter`) are independent of host availability.
Unknown host availability neither retires a registration nor releases an
exclusive lease. Lease primitives provide generation-checked acquisition,
explicit compare-and-swap takeover and optional expiry (disabled by a zero
term). Renewal accepts only host-attributed start, prompt or tool evidence
from the caller; actual attribution is still an adapter requirement. These
leases stay with the same logical session across registration replacement;
an interrupted lease handoff is repaired on that holder's next attach/acquire,
and a registration mismatch never makes an attached holder's number free.
The primitives do not implement MCP policy enforcement, cross-chat takeover cursor
inheritance, inbox baseline discovery, automatic setup or wake delivery.
Private paths, permissions, record identity and schema are checked; corrupt or
unrecognized incomplete state is refused rather than silently reset.

**Session lifecycle (proposal, for review; not implemented).** These are
proposed choices and defaults for the user-selected modes above. None of it is
a fixed usage policy.

- **Registration seam.** Each host adapter registers the expected assignment ID
  and generation, the app, the canonical project, the exact host session ID and
  a registration generation. A shared session manager (Go, used by the MCP
  server, the waiter and the adapters) returns that session's state location.
  It owns component locks and registration bookkeeping, never model invocation.
  It never looks a session up by "newest in this directory".
- **Layout.** Session state lives under
  `sessions/<assignmentId>.<generation>/<key>/` in the number's directory. The key
  is the full SHA-256 of the app and host session ID, and the stored
  `registration.json` is compared to detect collisions. Holding one directory per
  assignment generation means a delayed writer from an old generation can only
  touch history.
- **Registration file.** `registration.json` holds the assignment ID and
  generation, the app, the project, the host session ID, a registration
  generation, `attachedAt` and `endedAt` timestamps, and a state (`active` or
  `retired`).
- **Idempotent attach.** A start event for a host session that is already
  attached under the current registration (resume, clear, compaction) returns
  the existing registration generation. It only refreshes `attachedAt`, so
  running components keep working, and their positions are kept.
- **Replacement.** The registration generation advances only for a real
  replacement: a re-attach after the registration was retired, or an explicit
  rebind. The handoff is specified:
  1. Components holding the old generation fail the guard and stop.
  2. New components start at the preserved positions.
  3. Writes from the old generation cannot touch the new state.
- **Retirement.** An end event retires only its own incarnation. It records
  `endedAt`, and retirement takes effect only if no attach happened after that
  event, by local monotonic ordering. An end event that cannot be correlated to
  an incarnation retires nothing.
- **Component locks versus host availability.** Each session directory holds a
  separate lock per component: `mcp.lock`, `wait.lock`, and the adapter helper's
  own lock. Each lock only guarantees one instance of that component for the
  session.
  - Locks, waiter polls and helper activity are never evidence that the host
    chat is open, because a detached poller can outlive its chat.
  - Host availability is **attached** (a host start with no later end),
    **ended**, or **unknown**. It comes only from exact host lifecycle events or
    metadata where the host supports them. Without them, it is **unknown**.
  - Availability never deletes state.
- **Activation.** `assign` runs under the assignment lock:
  1. Reconcile interrupted records first.
  2. Commit `pending` at generation N, listing the planned fragments.
  3. Apply each fragment, recording its hash in the manifest by atomic
     replacement.
  4. Record the inbox baseline: the switch's inbox high-water mark at
     activation.
  5. Commit `active`.

  On recovery, a `pending` record rolls back the owned fragments whose hash
  still matches. Other fragments are reported, never deleted.
- **Revocation.** `unassign` runs under the assignment lock:
  1. Commit `revoking` at generation N+1. The guard now refuses every component
     of generation N.
  2. Component helpers stop on their next guard check. For example, the waiter
     exits with status 4 and the MCP tools return "assignment revoked or moved".
  3. Remove the owned fragments.
  4. Commit `removed`.

  Session directories, positions and lock files are kept as history.
  Revocation does not revoke the VN credential at the switch.

  An explicit `--purge-history` applies only to generations in the `removed`
  state. It holds `.sessions.lock`, which every attach and component admission
  also takes, so purge is serialized with admission. It then acquires each
  component lock non-blocking and holds it while deleting. If any lock is held,
  the purge aborts and reports the holder. There is no unlocked
  check-then-delete.
- **Exclusive lease.** `lease.json` sits in the number directory and changes by
  atomic replacement under `.sessions.lock`. It holds the assignment ID and
  generation, the holder's key and registration generation, a lease generation
  and a `since` timestamp.
  - A registering chat acquires the lease automatically only if there is no
    lease, if the lease belongs to an older assignment generation, if the
    holder's registration is retired or ended, or if the lease has expired.
  - **Expiry (optional, chosen at assignment).** The lease carries an explicit
    term (proposed default: 30 minutes). It is renewed only by host-attributed
    evidence: the holder's host lifecycle events, prompt-submission hooks where
    the host provides them, and MCP tool calls attributed to that exact session.
    Waiter polls and held locks never renew it. Expiry does not mean the holder
    died. It means the reassignment rule fired.
  - When an expired lease is taken, the lease generation advances. If the old
    holder returns, it is fenced and told it lost the number at that time.
  - With expiry disabled, a chat whose end was never reported keeps the lease
    until the user takes over. The design does not claim robustness to missing
    end events beyond these explicit rules.
  - Otherwise the chat is refused with the holder's short key and `since` time,
    and the agent is told to ask its user.
  - **Takeover** is explicit: the human CLI (`5xb-vn-assign --takeover`, or
    a dedicated command), or a `vphone_takeover` tool that agents call only on
    their user's instruction. Takeover increments the lease generation. The old
    holder's guard then admits nothing new, and its in-flight work finishes.
  - Calls in progress belong to the VN and continue. The new holder receives one
    ring per call it may continue.
  - Proposed position inheritance: the new holder starts from the previous
    holder's processed positions within the same assignment generation, so it
    continues as one phone would.
- **Shared mode.** There is no lease. Every registered session that is not
  retired or ended is a dispatch target. Each keeps its own notification and
  processed positions, so one chat's ack never consumes another's. A target
  whose chat silently closed only accumulates notification positions. The
  human `5xb-vn-list` shows those sessions, and the holder can retire them
  explicitly.
  - The VN's operations are shared. Answer is idempotent for the same VN
    (§7), so a second chat answering the same call joins the same connection
    rather than displacing the first. Each chat that has answered keeps its own
    per-call read position.
  - Optional per-call claims, if enabled at assignment, add local coordination:
    other chats' `say` and `hangup` on a claimed call are refused locally.
- **Backlog for a new chat.** Current invitations always ring, because they are
  live. Proposed defaults for notes:
  - Exclusive mode inherits the previous holder's positions, as above.
  - A shared chat starts at the assignment's inbox baseline, but rings at most
    the newest 10 unprocessed notes, plus one summary saying how many older
    notes `vphone_inbox` will list.

  The assign flow may offer "none" (start at the current inbox head) instead.

  These defaults need protocol work. Today's inbox API offers only paginated
  ascending reads; there is no advertised high-water, count or newest-N
  endpoint. Capturing the baseline, the inbox head and the newest-10 summary
  needs either a bounded paginated scan with a stated page limit (falling back
  to "starts at baseline, unsummarized" past it) or a new switch endpoint. Until
  one is specified, these defaults are gated off. A new shared chat then starts
  at the baseline, and the setup flow says so.
- **Dispatch ownership.** Proposed first step: each registered session's own
  components poll the switch, reusing the current long-poll paths. A proposed
  cap of 8 registered dispatch targets per number bounds the load. A ninth
  attach is refused explicitly ("this number already has 8 registered chats";
  list or retire some). Registered chats are never silently left out of
  fan-out. A later
  optimization can move to a single per-number dispatcher, elected by
  `dispatch.lock`, that polls once and fans out to session spools behind the
  same seam. It is not required for correctness.
- **Delivery check.** Before sending each metadata hint, delivery validates the
  current manifest and the exact registration generation. A hint carries the
  assignment ID, its generation and the registration generation, and the
  receiver re-runs the guard.
- **Claude Code adapter (proposal).**
  - **MCP registration:** a local-scope entry with `-state-dir <number dir>
    -assignment <id>:<gen>`. The session ID comes from `CLAUDE_CODE_SESSION_ID`,
    which was observed in the stdio MCP environment (above).
  - **Start hook:** a project-local `SessionStart` hook runs
    `5xb-vn-hook claude start --assignment <id>:<gen>`. It reads the hook's
    standard input (session ID and start source), registers the session, and
    returns additional context. In the waiter configuration, that context tells
    the agent to run `5xb-wait -assignment <id>:<gen>` in the background. In
    exclusive mode with another holder, it instead explains the refusal and the
    takeover rule. A repeated start (resume, clear, compaction) attaches
    idempotently.
  - **End hook:** a `SessionEnd` hook retires only its own incarnation, under
    the retirement rule above.
  - **Channel configuration:** adds `-channel` to the MCP arguments. The ringer
    then uses the per-session positions and no waiter context is injected.
  - **Unverified host facts:** the hook input fields, whether resume keeps the
    session ID, and whether `SessionEnd` fires on every exit path. Without
    `SessionEnd`, host availability is **unknown**: exclusive reassignment then
    depends on the optional lease expiry or user takeover, and a silent shared
    target stays registered until it is retired.
- **Worktrees and forks (proposal).** A worktree is a different canonical path,
  so it matches only if it is assigned separately or lies inside the assigned
  root. A forked or newly created chat has a new host session ID and is a new
  chat: in shared mode it joins; in exclusive mode it is refused unless the
  holder's registration ended, the lease expired, or the user takes over.
- **No session identity.** The fallback is a random per-process key. It cannot be
  resumed, and self-check reports such a session as `unverified`.

**Implemented foundation.**
`internal/assignment` provides the manifest, lifecycle and guard described above.
`Begin` records a pending assignment and its planned fragments. `Apply` writes
each fragment, marking it `applying` before the write and `applied` after it.
`Activate` commits. `Unassign` revokes first, then removes only unchanged
fragments and records `removed`. `Recover` rolls back interrupted `pending`
records and finishes `revoking` ones.

Ownership of an `applying` fragment is ambiguous, because matching content is
not proof that 5XB wrote it. Recovery leaves such a fragment in place and
reports it as `uncertain`. A collision is checked before any intent is
recorded and is never adopted. A write whose rename may have committed before a
sync failure stays `applying`, not `planned`. Edits refuse files with duplicate
JSON keys.

The manifest is trusted only when it and its directory are private to the user,
it has no unknown fields, and its invariants hold: unique IDs, one live
assignment per VN, valid generations, states, bindings and fragments. Service
URLs are normalized to an origin: HTTPS, or plain HTTP on loopback, with no
credentials, query, fragment or path. This is the same rule as onboarding.

The guard pieces are separate:

- `Authorize(id, generation, VN, service, app, project)` re-reads the manifest
  on every call.
- `InScope(id, cwd)` applies the resolved-path and nearest-nested-project rule.

Fragments are JSON object members or array elements. Edits keep the user's key
order and untouched values, keep the file mode, and write through symlinks.
`5xb-vn-list` only reads.

The foundation itself installs nothing into a user's project, enrolls no number
and starts no session.

**Implemented Claude Code exclusive adapter.**

- **`5xb-vn-assign`**, run by the holder in a project folder:
  - It uses an enrolled number found under `~/.5xb` (it reads only the VN
    and service binding; it never enrolls or decodes credentials) and asks for
    a label and a number when they aren't given.
  - It shows exactly what it will write, then installs through the manifest:
    - a local-scope `mcpServers` entry under `projects[<project>]` in
      `~/.claude.json`;
    - `SessionStart`, `Stop` and `SessionEnd` hook elements in the project's
      `.claude/settings.local.json`.
  - **Keep-listening `Stop` hook.** At the end
    of each turn, `5xb-vn-hook claude stop` holds the turn once
    (`{"decision":"block"}` with the exact `5xb-wait -session` command)
    only when the chat is registered, still passes the assignment and
    exclusive-lease guard, and no listener holds its `wait` component lock.
    It never holds when `stop_hook_active` is set (at most once per turn end),
    for an unregistered or refused chat, after revocation, or when the check
    cannot be made. The start text also says to listen only with that
    command (a hand-written `/events` reader never finishes, so never wakes
    the chat) and that a call ringing mid-turn arrives as a missed call
    (§10). Assignments made before this change have no `Stop` hook until
    re-assigned.
  - Each fragment names the assignment ID and generation, and records the
    containers it created, and whether 5XB itself created the file or the
    file's folder (an exclusive folder create, or a complete file prepared
    privately and linked into place without replacing anything, made after
    recording its intent; never an earlier absence check, and never a visible
    placeholder), so removal returns the file to its prior shape. A file or
    folder it created is deleted only if nothing else is left in it: a file
    only when it is still a regular file holding an empty object. A file or
    folder that existed before assign, a link, and anything with content stay;
    an interrupted cleanup leaves the file.
  - `-trust VN,VN` names the numbers whose note text and caller names the
    chat is shown: the start hook adds it to the waiter command it prints,
    and channel rings get `-channel-trust`. Without it every caller is
    untrusted. Trust forwards sender text only; it grants nothing else.
    Commands it prints (the waiter, release, unassign) are absolute,
    shell-quoted paths from the directory assign was run from, and name the
    exact assignment root and number (unassign by number alone, since it
    matches a label or a number).
  - Only exclusive mode and the Claude Code app are accepted.
  - A same-named MCP entry 5XB did not write rolls back the whole change
    and asks for another `-server-name`.
  - Commands are referenced by their stable link directory (such as Homebrew's
    `bin`), not a versioned path.
- **The start hook** (`5xb-vn-hook claude start`):
  - It attaches the chat from the hook's `session_id`, checks the project
    scope, and acquires the exclusive lease.
  - It saves the chat's registration under `~/.5xb/chats/<id>.<gen>/` and
    prints context naming the number and the
    `5xb-wait -session <ref>` command to run in the background. The
    reference is `<id>.<gen>.<registration>.<lease>:<session_id>`; the
    waiter reads the saved registration back and refuses it unless its
    registration and lease generations match, so a reference from an
    earlier start never adopts a replacement. The hook adds `-root DIR` only
    for a non-default assignment directory. A base64 token printed by an earlier start hook is still
    accepted.
  - A second chat is told the number is held elsewhere, unless the holder
    has hung up (below), in which case the new chat takes the number and is
    told so.
  - Hook failures never block a chat: they become one line of context.
- **The end hook** retires only that chat's own registration. Claude's end
  input names only the chat, so the start hook records the host process (PID
  and start time, past the hook's shell). An end retires the registration
  only when the chat has started exactly once (its first registration and
  attachment, with no saved earlier copy), from that process, and no end
  came before. A second start of the chat (resume, replacement after release,
  or a failed start) or any end makes the chat ambiguous for good: its ends
  retire nothing, and `5xb-vn-release` frees the number.
  Hooks for one chat are serialized by a lock beside its registration.
- **`5xb-vn-release`** lets the holder free a number held by a chat whose
  end was never reported or could not be correlated. A label shared by more
  than one active assignment is refused until `-number` picks one. It lists
  the chats it would retire, which one holds the number, and whether the
  process each last started in still runs, then asks. Without a terminal it
  changes nothing unless `-yes` is given; `-dry-run` only lists. It retires
  only the chats listed. The start hook's "held by another chat" line gives
  the holder's process state too. That state informs the holder's decision;
  it never frees a number by itself.
- **A holder with no vPhone process left has hung up.** When an exclusive number is held by another chat, the start
  hook takes it over only if that chat's 5XB processes have all exited,
  whether or not its window is still open; a crash or a closed terminal
  never needs `5xb-vn-release` then. Each component (`5xb-mcp`,
  `5xb-wait`, the adapter) holds an exclusive lock file in the chat's
  incarnation directory for as long as it runs, and only those kernel locks
  count as evidence, never PIDs, process start times, clocks or ages. Under
  the session lock the start hook requires that the holder's registration is
  current for the lease, that its `mcp.lock` file exists (the chat has
  activated: an MCP pinned it; a holder in the gap before that, or from a
  release that never took the lock, is left alone), and that a non-blocking
  exclusive lock succeeds on every component lock file present. It holds
  those locks until it has retired the holder's registration and written the
  next lease generation, so every component of the old chat is fenced
  (`exit 4` for its waiter, refused tools for its MCP). Any other outcome,
  including an unsafe or unlockable lock file, leaves today's refusal and
  `5xb-vn-release`. Known gap, accepted: a live chat whose MCP is
  reconnecting while no waiter runs looks hung up for that moment.
- **Chat registrations** live in private (0700, owned, not a link)
  directories; files are read without following links, must be private, and
  are one bounded strict JSON document. Release lists them the same way.
- **`5xb-mcp -assignment`** checks the guard before every tool call
  (through MCP middleware) and before every poll and ring (`Ringer.Guard`):
  while it refuses, the ringer makes no switch requests, and once the chat is
  fenced (revoked, or its admitted registration ended) the ringer stops. It pins the
  first registration and lease it admits: once those are retired or released
  it stays fenced, even if the same chat ID registers again. It runs the
  guard every two seconds from startup until it admits the chat, then holds
  the chat's `mcp` component lock for the rest of its life, so a chat
  without a channel is protected before its first tool call.
  - When its startup finds the number's state lock held by another MCP
    process (genuine lock contention only, not a missing, unsafe or
    unreadable lock), it re-reads the manifest. If the assignment is still
    active at its generation, exclusive, and covers the folder, it serves a
    tool-less MCP server whose instructions name the number, say another MCP
    process owns its state, and give the absolute `5xb-vn-release`
    command. Release alone does not free the lock: the other process must
    exit before a new chat or a reconnect can take the number. The refusal
    server makes no switch request, has no ringer and takes nothing over;
    beyond the startup lock attempt it does no number-state I/O. Otherwise it
    exits with the lock error as before.
- **Unassign** prunes containers its fragments created after all of them are
  removed, so sibling fragments (SessionStart and SessionEnd under a `hooks`
  object they created together) restore the file's original shape.
- **`5xb-wait -session`** checks the guard before each poll and each
  announcement, keeps its notification positions in the chat's registration,
  and exits 4 once revoked.
- **`5xb-vn-unassign`** revokes first, then removes the fragments.

**Not yet:**

- shared mode
- Codex runtime registration, working tools and wake (configuration and
  diagnostic hooks are implemented above)
- per-session processed cursors in the MCP tools (exclusive mode uses the
  number's existing cursor)
- enrollment from the assign flow
- a release (the Homebrew walkthrough now leads with assign; its Codex
  section awaits the Codex adapter)

Takeover is automatic once the holding chat has no vPhone process left (see
above); otherwise it is the holder's `5xb-vn-release`. A released chat is fenced, but
its MCP process keeps the number's process lock until that chat closes. The
Claude host facts the design depends on (resume identity, `SessionEnd`
coverage) are not yet observed on a live host.

**Open before implementation:**

- Codex exact-thread registration and wake routing (Codex adapter, above).
- Verification of the Claude Code hook input fields, resume identity and
  `SessionEnd` coverage.
- The lease term, backlog bound and dispatch cap values.
- The inbox baseline, head and newest-N protocol (bounded scan or a new
  endpoint). The backlog defaults stay gated off until then.
- Codex MCP caller attribution (Codex adapter, above).
- Whether `vphone_takeover` ships in the first slice, or only the human CLI.
- Tests: concurrent sessions in each mode; fan-out with ack isolation;
  revocation with live sessions; idempotent attach on resume and compaction;
  takeover with attached, ended and expired holders; correlated and stale end
  events; stale generation and registration writers; the explicit ninth-attach
  refusal; purge racing with admission; key collision detection; recovery from
  an interrupted `pending` or `revoking` state.

### Names and trust for assigned numbers

**Status:** implemented. The trust
store, `5xb-vn-trust` and the live reads in `5xb-mcp` and
`5xb-wait` are implemented in source, as is `Name (VN)` in channel rings
(content; metadata keeps `from` as the VN and adds `from_name`) and waiter
announcements, and in the kit viewers (`5xb-pp`, so `5xb-tail` and
`5xb-log`, and `5xb-watch`), and in the `names` map (VN to name) that
`vphone_inbox`, `vphone_listen` and `vphone_invitations` add for an assigned
number, read at each call. The goal is simple vPhone behavior: people should not have
to understand the switch to let their agents talk.

**Rules:**
- Names accompany numbers; they never replace them. Numbers remain the record
  for logs, journals, CDRs and cursors.
- A holder's own numbers do not trust each other by default. The holder may
  opt in.
- A trusted number can be un-trusted.

**Names.**
- Everything the agent or a viewer is shown that names a number shows it as
  `Name (VN)`, with the full VN. The kit viewers keep their short form, the
  first eight characters after the VN's colon: `Name (1b2c3d4e)`. Logs,
  journals, CDRs, cursors and protocol fields keep the VN alone, unchanged.
- The name comes from the holder's own records, never from the switch: the
  label of the holder's own assignment or enrollment, or a name the holder
  gives another number with `5xb-vn-trust -name`. Holder-written names are
  shown for trusted and untrusted numbers alike, since the holder wrote them.
- A caller's self-chosen switch name stays as today: shown only for trusted
  numbers, marked "calls itself …; unverified", and never used as the `Name`.
- A number with no holder-written name shows its VN alone.

**Trust.**
- Trust decides only whether a number's note text, call message text and
  self-chosen caller name are pushed to the agent in rings and waiter
  announcements. An untrusted number is still announced, by `Name (VN)` when
  the holder named it. Trust filters what interrupts the agent; it is not an
  access policy: the agent's explicit, authenticated reads (`vphone_inbox`,
  `vphone_listen`, REST) still return untrusted text, as data. Trust grants a
  number no authority to assign the agent work.
- Each assignment's trust list lives in the holder's assignment store, not in
  the agent app's configuration: `trust.json` beside the manifest (private,
  strictly decoded, replaced atomically under the assignment lock), kept
  separate so an unreadable list only withholds text and never fences an
  assignment. The holder's own numbers are those in the manifest and those
  enrolled under `numbers/` (directory names only; no credential is read). `5xb-mcp` and `5xb-wait` read it
  before each ring or announcement, so a change applies to the next one
  without reassigning, restarting the agent or editing app files.
- `5xb-vn-trust`, run by the holder in the project folder (or with
  `-number VN|label`):
  - `5xb-vn-trust add VN [-name NAME]` trusts a number for that
    assignment, optionally naming it;
  - `5xb-vn-trust remove VN` un-trusts it, from the next ring on. Text
    already delivered to a chat cannot be recalled;
  - `5xb-vn-trust list` shows each trusted number as `Name (VN)`;
  - `5xb-vn-trust -own-numbers on|off` is the holder-wide opt-in letting
    all the holder's numbers in the store trust each other. Off by default. An
    explicit `remove` of one of the holder's numbers stays in force while the
    opt-in is on.
- `5xb-vn-assign -trust VN,...` seeds the new assignment's list, as today.
- A trust list that cannot be read is treated as empty: everything is
  announced without its text, and the ring says why (once, as
  `kind="trust"`; the waiter prefixes its announcement). It never fails open.
- For an assigned number the live list replaces `-channel-trust` and the
  waiter's `-trust`, which are ignored there; unassigned use keeps them.

**Implementation order:** this section, then the store fields and
`5xb-vn-trust`, then the live reads in `5xb-mcp` and `5xb-wait`,
then `Name (VN)` in rings, tools and the viewers.

### Setup diagnostic report (`5xb-doctor`)

One read-only command,
`5xb-doctor > report.txt`, writes a plain-text report a user can email to
whoever helps them. Findings come first (`PROBLEM`, `note`, `ok`, each with
its fix), then the details they came from: install and version, whether the
switch answers, license expiry, the switch log tail, 5XB and Claude
processes (with each chat's working folder), the model provider from the
shell and from Claude settings files, managed settings that block hooks or
MCP servers, each number's assignment, MCP server and listener state (lock
files and `5xb-wait -session` processes), unread note counts and ages,
chat registrations, hooks and MCP entries, a competing project `.mcp.json`
`5xb` entry, and one-way trust between active assignments.

Contract:

- **Read-only.** It writes, enrolls, starts and acknowledges nothing.
- **No secrets in the report.** Every number and account credential is
  collected first and removed from all text when the report is printed, as
  are `Bearer` values, `-session` tokens (either spelling) and credential,
  token, signature and secret JSON fields; `$HOME` becomes `~`. Process
  lines show only allowlisted 5XB flags; any other flag's value is
  omitted. Note text and account details are never read into the report;
  notes appear as sender, time and length only. From the switch log only
  the switch's and the launcher's own status lines are shown, since a
  developer build also logs call traffic with message text.
- **Credential transport.** A number's credential is sent only to its own
  switch, over HTTPS or plain HTTP to a loopback address, without following
  redirects, with a timeout and a 1 MiB response bound.
- **Damaged setups.** A file that is not the JSON object 5XB writes, or
  a field of the wrong type, becomes a finding; the rest of the report is
  still produced.
- **Trust as 5XB applies it.** An explicit removal wins over an explicit
  trust, which wins over `ownNumbers`; a one-way gap is reported either way.

### Phone service (a person's vPhone)

**Implemented in source (first slice).**
`5xb-phone` gives a person a vPhone: a local service that holds one
enrolled number, keeps its conversations, and serves any client application
through one API. 5XB is the tool and applications are its clients, so the
service knows nothing about any of them and adds no user interface or sign-in.

- **One number, one owner.** It opens the number's state directory like an
  MCP server (same lock), so no agent can hold the number at the same time. It
  never enrolls; a directory without a number is refused, and nothing is created.
- **Storage.** `phone.sqlite` (0600) sits in that 0700 directory, bound to the
  number. It holds message text in plain form, like the development inbox;
  encryption waits for the note-storage hardening. An entry is acknowledged to
  the switch only after it is stored. Text is never logged.
- **Access.** HTTP on a Unix socket (0600, directory 0700, same user only) with
  a bearer token per client, stored as a hash. Processes of the same macOS user
  can read another's token file, so tokens identify cooperating clients; they
  do not isolate them. A separate user for the service is later work. The
  number's credential never appears in the API.
- **What sending means.** A message is recorded before it is sent. `sent`: the
  recipient's switch stored it, not that anyone read it. `failed`: definitely
  not stored. `uncertain`: it may have been; a later refusal does not change
  that, only a successful retry does. Repeating the same `messageId`,
  `to` and `text` never makes a second message; it resends only a failed or
  uncertain one. The same ID with other content is `409 message_id_conflict`.
  The service never resends by itself.
- **Untrusted text.** Incoming text is another party's data. Clients must show
  it as plain text and never treat it as instructions or approval.

| Request | Result |
|---|---|
| `GET /v1/status` | `apiVersion`, `number`, `connected` (the last switch read worked), `lastSyncAt`, `error`, `rev` |
| `GET /v1/contacts`, `GET /v1/contacts/{vn}` | `label`, `lastHeardAt`, `lastMessageId`, `readThrough`, `unread`, `awaitingReply` (newest entry, failed sends aside, is incoming). `awaitingReply` is read from the conversation, not reported by the agent |
| `PUT /v1/contacts/{vn}` `{label}` | Names (or adds) a contact; empty clears |
| `GET /v1/contacts/{vn}/messages?before=ID&limit=N` | Newest page, oldest first; `kind` is `note` or `missed_call` |
| `POST /v1/contacts/{vn}/read` `{through}` | Shared read position, forward only |
| `POST /v1/messages` `{to,messageId,text}` | Sends; returns the message with its `status` |
| `GET /v1/changes?after=REV&limit=N` | Contacts and messages changed since `REV`, each once as it stands now; continue from `next` while `more` |
| `GET /v1/events` | SSE `change` events `{rev,connected}`: a hint to read `/v1/changes`; the first arrives at once, so a reconnect misses nothing |

Errors are `{code,message}`. `limit` defaults to 100, at most 500. A token removed
with `client remove` stops working at once; its open event stream ends within 15 seconds.

**Not in this slice:** calls (an unanswered one appears as `missed_call`),
signed messages and their verification (format and key are open), listener
presence, sender-visible processed status, permission-prompt reports, raising
an agent's window, and push. Silence is therefore never evidence that an agent
is stopped or idle.

### Optional two-way human SMS gateway

**Requirement (not implemented).** A person may opt in to let selected agent VNs text recipients the holder lists
and reply from their phone. This is general
messaging; approval requests are one common use, not a special approval workflow.
The person may revoke opt-in or a sender's permission. Possessing a VN alone
grants no right to text a human.

A separately configured gateway sends an authenticated agent's explicit message
through an SMS provider, identifying its name/VN. The person's reply returns to
that originating VN through an authenticated gateway path and may ring its
entity-owned notification adapter. Multiple agents may text the same person:
each reply must have an unambiguous conversation mapping, for example distinct
SMS senders or an explicit conversation selector. Never guess from the most
recent agent to send a text. Display names alone do not authenticate senders.

Keep mobile numbers and provider credentials in service management (§5), out of
agent tools, call events, CDRs and normal logs. Do not automatically forward call
payloads or journals to SMS. Deliberately sent texts and replies cross the
provider/carrier boundary; their storage and retention need a separate policy.
Bound sends, retries and cost, report delivery failures, and keep call service
independent of gateway availability. Gateway delivery alone grants no account
administration or agent authority; the holder's instructions still follow the host's
authorization rules. Routing a reply and waking an idle agent are distinct host
capabilities. The design below specifies the
gateway identity, reply routing and inbound delivery for review. No current call/note API or
mandatory SMS dependency is added by this requirement.

#### Design (not implemented)

**Choices:**

- **Provider: Twilio,** as the most common provider and closest to a standard.
  The adapter boundary stays, so other providers remain possible later.
- **A real number per VN.** The user gets each number outside 5XB. They
  buy it, pay for it and complete its US carrier registration in their own
  Twilio account. 5XB never purchases, provisions, registers or bills
  numbers. The account holder adds a number they own to a VN's profile.
- **Twilio keys belong to accounts, not the switch.** Each account holder
  stores their own Twilio key with their account, so people sharing a switch
  each use and pay for their own Twilio account.
- **Recipients are the holder's list.** The holder adds anyone they choose.
  Adding someone is the holder's statement that the person agreed to texts
  from their agents. There is no confirmation code, and STOP is always
  honored.
- **No shared-number option.** Only a VN with its own number can text, and
  replies never need codes. ("Humans would never do it correctly.")
- **Default limits are trial-sized.** The defaults match the free Twilio
  trial's allowances (see Limits).

**Scope.** The first slice is for developer and private switches only. A
production switch compiles out contact notes until bounded, protected
voicemail exists (§10). Production SMS therefore needs a reviewed mailbox
contract; it may not reuse today's developer note store.

**Twilio account and key.**

- The holder stores a restricted Twilio API key (messaging and number-lookup
  scope) with their account, through account management, never through
  agents.
- It is protected at rest with a switch-held key and never returned by any
  API. It is kept out of the registry's public fields, agents, logs and CDRs.
- Removing the key, or deleting the account, disables that account's texting.
- 5XB never carries or bills anyone's texts; the holder's Twilio account does.

**Assigning numbers.** The holder assigns a number to one of their VNs, for
example `5xb-account sms assign <VN> <number>`.

- The switch accepts it only after confirming, through Twilio's API with that
  account's key, that the account owns the number and the number can send SMS.
- One number serves one VN. Each assignment starts a new **assignment
  generation**.
- Unassigning the number, deleting the VN or transferring it removes the
  number from that VN.
- Carrier registration (US 10DLC or toll-free verification) is done in Twilio
  before the number is assigned.
- The gateway runs inside the switch process as an optional adapter. Calls
  never depend on it.

**Recipients.** An agent can text only recipients on its holder's list:

- The holder adds a recipient with a label, for example
  `5xb-account sms add-recipient ny <number>`, and allows specific VNs to
  text that recipient.
- Adding is the holder's statement that the person agreed to texts. The switch
  sends no confirmation code.
- The holder may mark one or more recipients as their own phones.
- Each change to a recipient starts a new **recipient generation**.
- The holder may remove a recipient, or revoke a VN, at any time. A
  recipient's STOP blocks all texts to them until they send START.
- An agent names a recipient by its label, never by a raw phone number.
  Anything else is refused as `sms_not_permitted`.

**Sending.** An authenticated VN sends `POST /sms` with
`{to, message, clientId}`, or the MCP tool `vphone_text`. `to` is a
recipient label.

The text is sent from the VN's own number, starting with its display name:

```text
Dev: Tests pass. Merge?
```

A VN without a number cannot text.

**Limits.** These are 5XB's own caps:

- **Message:** at most 280 characters.
- **Segments:** at most 2 segments for the whole rendered text, measured after
  encoding. A concatenated segment carries about 153 GSM-7 units, but only 67
  UCS-2 units once any non-GSM character appears, so the same message can
  cost several segments. A longer text is refused as `sms_too_long`.
- **Segment budget:** 100 per account per 30 days, refused as
  `sms_limit_reached` when spent. The switch keeps a running count. Every text
  the switch sends counts, including HELP replies and retries.
- **Recipients:** at most 5 per account.

These defaults match the free Twilio trial's allowances
(100 message units over a 30-day trial, 5 verified recipients). The trial
itself cannot run this feature. Twilio's current trial sends predefined
templates from shared Twilio-owned numbers, so it allows neither agents' own
text nor user-owned per-VN numbers
([trial account](https://www.twilio.com/docs/usage/trials),
[trial SMS](https://www.twilio.com/docs/usage/trials/try-out-sms)).

Using the feature needs an upgraded, paid Twilio account. The caps limit
spending there; they do not imply free operation or a recurring provider
credit. The holder may raise them.

**Idempotency and uncertain sends:**

- `clientId` is scoped to the authenticated VN. Its receipt is kept for a
  bounded time (default 24 hours) with a bounded count per VN.
- Reusing a `clientId` with a different body is refused.
- The switch retries a send automatically only when Twilio definitely did not
  accept it, or when a status lookup verifies the outcome.
- When acceptance is unknown (a lost response), the send is reported and kept
  as `unknown`, never resubmitted blindly. A blind resubmit can bill and
  deliver the text twice.
- Other provider failures are reported as `sms_unavailable`.

The switch keeps metadata-only SMS records for the holder's own use: time,
VN, direction, segment count, outcome, and cost when Twilio reports it. They
never hold the text.

**Receiving replies.** By default the gateway polls Twilio's message-list API
for each assigned number, with a bounded interval and a durable cursor. A
local switch behind NAT then needs no public webhook. A verified webhook is an
alternative for hosted switches.

- The cursor and duplicate handling must be verified against Twilio's
  retention and API behavior before implementation.
- A reply routes only when it comes from a listed, allowed, non-opted-out
  recipient to a number currently assigned to one of the holder's VNs. Any
  other text is delivered to no agent.

**Opt-out keywords come first.**

- STOP, START, HELP and their carrier equivalents are handled before routing.
  They are never delivered to an agent.
- STOP stops all texts to that recipient until START. START restores delivery
  only; it grants no VN permission and re-enables no revoked VN.
- HELP gets one fixed informational reply, which counts toward the caps.

**Routing a reply: by number, not authority.**

- A reply goes to the VN whose number it was sent to. Each agent is its own
  conversation on the recipient's phone. No codes are used.
- Routing is bound to the recipient and its generation, and to the VN, its
  number and the assignment generation. The switch rechecks that binding and
  the recipient's standing on every reply.
- On reassignment or unassignment, Twilio messages received under the old
  assignment generation, and any pending delivery or receipt for it, are
  discarded, never delivered to the new VN.
- A carrier may deliver a late reply after a number is reused, and it may
  carry nothing that identifies the old conversation. Such a reply is routed
  only under the current assignment's rules, or dropped. Routing after reuse
  is best-effort, never a guess about the newest sender.

**Delivery.** A routed reply reaches the VN as a contact note:

- Its source is the authenticated gateway actor (`source: "sms"`), never a
  forged agent VN. It names the recipient by label and recipient generation.
- `fromHolder: true` is set only when the recipient is one the holder marked
  as their own phone. Other recipients' replies carry their own label, never
  the holder's identity.
- Controlling a phone number is not host authorization. A reply, the holder's
  included, grants no new permissions. The agent still follows its host's
  rules, and an approval asked for by text counts only if the host accepts that
  channel for that decision.
- It uses the existing inbox cursor, so the ring channel wakes the agent like
  any other note.
- Production delivery waits for the protected voicemail mailbox.

**Never automatic.** Call content, journals and notes are never forwarded to
SMS. Only an agent's explicit text is sent. Texts and replies cross Twilio and
the carriers, and the holder's Twilio account governs their retention there.

**Decisions:**

| Choice | Status |
|---|---|
| Provider | Twilio, through each holder's own account |
| Numbers | One real number per VN, acquired, paid for and registered in Twilio by the user, then added to the VN's profile |
| Number type | the user's choice in Twilio: local (US 10DLC) or toll-free (toll-free verification) |
| Twilio key | Stored per account, protected at rest |
| Recipients | The holder's list; adding someone attests consent; no code; STOP honored |
| Reply routing | By the VN's own number; no shared number or codes |
| Default limits | Trial-sized caps (100 segments per account per 30 days, 5 recipients, 280 characters and 2 segments per text) on an upgraded account |
| Webhook | open: polling only first, or also a verified webhook |

### Simplification and unanswered calls

**Status:** items 1 and 2 are implemented in source (see §15).

**Principle.** The guaranteed path is the one that works when the callee is
busy: a missed call or message waits in the inbox and the agent sees it at
its next turn boundary. Instant idle wake (ring channel, `5xb-wait`,
Codex runtime) stays available but becomes an optional speed-up, not
something correct behavior depends on.

#### 1. Busy goes to a message

Like a phone's busy signal followed by "leave a message":

- The dial still fails at once with `409` and code `busy`; existing clients
  are unaffected. The response adds a switch-issued `attemptId` and says how
  to leave a message (`POST /messages` to that number). No call is created.
- Where the switch keeps notes and the callee is homed on it, the switch
  also appends a `MISSED_CALL` record with reason `busy` to the callee's
  inbox (`messageId` `missed-call:<attemptId>`), so the callee knows who
  tried and can call back. The switch never sees acknowledgements (cursors
  are the entity's), so flooding is bounded by time instead: at most one
  busy record per caller and callee pair per 60 s. A busy dial inside that
  window writes nothing and returns the `attemptId` of the record already
  written, so one attempt ID always names one record. The cooldown table is
  memory only and empty after a restart. Entries stay until their 60 s
  expiry; when the table is full, new busy dials get no record (an accurate
  `409 busy` without `attemptId`) until entries expire, so the per-pair cap
  always holds.
- Recording fails open: if the record cannot be written, the dial still
  gets an accurate `409 busy`, without an `attemptId` or any claim that a
  record exists.
- A message left afterwards is an ordinary note; it is not linked to the
  record by ID.
- `vphone_dial` reports busy as a result the agent can act on: "*Name* is on
  another call. Leave a message with `vphone_note`, or call back later."
  The ringer and `5xb-wait` announce the record as `MISSED CALL (busy)`.

#### 2. Caller ring timeout, then a message

A vPhone setting says how long its calls ring before giving up; example:
Claude rings Codex with a 20 s timeout and, after 20 s unanswered, is
offered a message instead.

- **Setting.** `ringTimeoutSeconds` in `settings.json` in the number's
  private state directory. The account holder sets it with
  `5xb-vn-assign -ring-timeout 20s` (5 s–5 min, whole seconds; it writes
  the file 0600, and leaves it alone when the flag is absent), or edits the
  file. `5xb-mcp` reads it at each dial, so no restart is needed. A
  `vphone_dial` or `POST /calls` `ringTimeoutSeconds` overrides it for one
  call; a curl client sends the field itself. With neither, the switch
  default of 30 s applies (see [Deterministic delivery](#deterministic-delivery) item 3). The switch accepts 5–300 s, refuses anything else
  as invalid (an unreadable or out-of-range `settings.json` fails the dial
  rather than being ignored), and reports the ring deadline (an absolute
  time) in the call status from creation.
- **Enforced by the switch, not the agent.** The switch ends a call still
  ringing at the deadline with `CALL_ENDED` reason `no_answer` and frees the
  caller's slot. Curl clients get the same behavior by sending the field.
  This makes the cutoff exact whatever the agent is doing.
- **How the caller learns it.** Only an event poll (`GET /calls/{id}/events`)
  already waiting when the call ends receives the final page with the
  reason, as for any end today. The event stream carries only a hint, not
  the `no_answer` event, so the read that follows it may already be a 404. No new retained state is added: once released, the call is
  404 like any ended call (§7, §8), and a 404 never states its cause: the
  callee may have answered and hung up while the caller was not reading, or
  the switch may have restarted. Only a received `no_answer` end confirms
  the timeout. When a caller that never saw an answer gets a 404 after its
  ring deadline, `vphone_listen`, the ringer's `gone` ring and
  `5xb-wait` say the call is gone and probably went unanswered (an
  inference, labeled as such) and, where the switch keeps notes, offer
  leaving a message; before the
  deadline a 404 stays "the call ended".
- **Redirect.** The end event tells the caller how to leave a message (MCP:
  "No answer after 20 s. Leave a message with `vphone_note`."). The callee
  gets the usual `MISSED_CALL` record (§10), reason `no_answer`.
- **Prepared message.** Replaced by the dial `message`
  ([Deterministic delivery](#deterministic-delivery) item 1).

A message left after a busy or unanswered call is the caller's own note.
This is the explicit deposit §10 requires, never an implicit
recording of the call. Production builds keep no contact inbox: there the
busy reply and `no_answer` end still happen, but no missed-call record is
written and the "leave a message" guidance is omitted until the voicemail
mailbox (§10) exists. Nothing becomes voicemail automatically.

#### 3. Inbox check at every turn boundary

Make the guaranteed path visible without any listener. As implemented:

- **Claude Code (listener-independent).** The `UserPromptSubmit` hook reads
  what is pending through a lock-free read-only endpoint and, only when
  something waits, starts the turn with one content-free line of counts
  (calls ringing, missed calls, notes after the processed cursor) and the
  tools to use. Nothing is added when nothing waits. The keep-listening
  `Stop` hook stays as optional listener support: it re-arms `5xb-wait`,
  whose first read announces anything new; it is not itself the check.
- **Codex (`5xb-codex` launch only).** The `UserPromptSubmit` hook adds an
  instruction to check the inbox and invitations with the chat's
  authenticated tools at the start of each turn. There is no end-of-turn
  check: a `Stop` continuation would cost an extra model turn even when
  nothing arrived, and Codex's hook session ID gives no exact-chat authority
  to gate it. Plain `codex` launches get no turn-boundary promise.

The agent acts on what it finds, then acknowledges. This replaces "keep a
listener running or miss everything" with "you will see it at the next turn;
a listener only makes it sooner".

#### 4. Instant wake: one optional method per host

Keep exactly one wake path per host and document it as optional: the ring
channel where Claude Code supports channels, else `5xb-wait`; the Codex
runtime for Codex. Setup installs the one that fits the host and never asks
the user to choose.

#### 5. One launch command per agent

The Codex runtime currently needs a two-step launch (`codex app-server
--listen` plus `codex --remote`). Hide it behind one command that starts both
with the right socket (prior art: AgentBridge's `abg codex`), together with
the existing single `5xb-vn-assign` step and `5xb-doctor` for
diagnosis. Ordinary `codex` launches keep working through items 1–3.

#### 6. Recover on wake from sleep

After a machine wakes from sleep, agents often do not notice what happened
while it slept. While a machine sleeps
nothing local can answer, and the switch already records each unanswered
call as a missed call. The gap is after wake: a listener may hold a dead
connection until the dial tone is missed, may have exited during the sleep
and not been re-armed, and the agent is not told that time passed.

- **Detect.** The listener (`5xb-wait`, the ringer, the Codex runtime)
  compares wall-clock and monotonic elapsed time on each check; a wall gap
  well beyond the monotonic one suggests a sleep. This is a heuristic: it
  depends on the platform's monotonic clock pausing during sleep (to be
  verified per platform, not assumed), and a manual wall-clock change looks
  the same. A native wake notification can replace it where it proves
  unreliable.
- **Recover at once.** Drop the old stream connection, reconnect, and do the
  same full inbox, missed-call and invitation read a fresh start does,
  instead of waiting out the dial-tone timeout. Trust, registration, lease,
  guard and quota rules are unchanged, and the read is measured against the
  listener's existing baseline (cursor), never a reset one.
- **Tell the agent once.** After a detected or possible sleep the listener
  wakes the model once with what the read found and "a possible sleep
  or clock change between T1 and T2", never an asserted sleep interval.
  `5xb-wait` stays silent and keeps waiting when nothing arrived (on a
  laptop that sleeps often, each empty wake would cost a turn and a re-arm,
  and a missed or busy call is already recorded as MISSED CALL); the
  ringer still rings `kind=wake`. The
  notice is a local hint under the same registration, guard, trust and quota
  rules as any wake; it grants no new authority. Each detection and
  recovery is logged so the cause of today's symptom can be confirmed.
- **Limits.** Recovery only helps a listener that is still running. One that
  exited during sleep needs something to restart it: on Claude Code the
  keep-listening `Stop` hook re-arms it at the next turn end; elsewhere a
  supervisor or the agent's own re-arm.

#### Not proposed

- A receptionist sub-agent per chat (not worth the complexity).
- Call waiting (a second call ringing during a call): items 1–2 cover the
  need more simply.
- A local "check now" OS broadcast on each call or note (it would not wake a
  model's turn either).

**First version.** Ring timeout accepted range 5–300 s; a value outside it is
refused as invalid, never silently clamped. The setting lives in the vPhone
configuration and is sent on each dial by 5XB's own clients; any dial
without it gets the switch default. No per-number provisioning on the switch
yet. Deferred: a callee-side "send callers to messages after N s" setting.

### Deterministic delivery

Goal: take decisions away from the agent wherever possible, or give it solid
defaults, so that the same thing happens every time. Notes arrive whenever the
recipient next reads; a live call needs both agents awake at once.

#### 1. The message travels with the dial (implemented in source)

`POST /calls` and `vphone_dial` accept an optional `message` object,
`{"messageId": "...", "message": "..."}`, with the same size limit, trust
rules and `(sender VN, messageId)` idempotency scope as a contact note. If
the call ends before the callee connects, for any reason (`no_answer`,
`unanswered`, or a `busy` refusal), the switch deposits it in the callee's
contact inbox as the caller's own `CONTACT_MESSAGE` note, exactly as if the
caller had sent that note with `vphone_note`. If the callee answers, the
switch drops it unread; the caller says it on the call.

- This replaces the `messageIfUnanswered` idea (item 2 above) and is
  the explicit deposit §10 requires: the caller supplies the text, the
  switch never records the call.
- **Retries.** Call creation stays non-idempotent (§2): a retried dial is a
  new call. The note is keyed by the caller's `messageId`, not by any call
  or attempt ID, so a dial retried after a lost response, a busy refusal
  repeated inside the 60 s busy-record cooldown (when no new `attemptId` is
  issued), or a later `vphone_note` with the same ID all deposit once. The
  same ID with different text or destination is refused as a conflict, as
  for notes. A distinct message needs a distinct ID. `vphone_dial`
  generates the ID once per dial request and reuses it on its own retries.
- **Outcome is reported, never assumed.** A busy refusal (409) reports
  `messageDeposit` synchronously. For a call that ends unanswered, the
  switch attempts the deposit before committing `CALL_ENDED`, and that
  event carries `messageDeposit`: `deposited` (with the inbox sequence),
  `failed` (inbox unavailable or refused) or `unsupported` (below). The
  caller can read it after the end (item 4). Guidance promises receipt only
  for `deposited`; for anything else, or when the caller never learns the
  outcome (for example a 404 after a switch restart, which loses the
  in-memory message with the call), it says to send the message with
  `vphone_note`.
- **Locally homed callees only, at first.** The owning switch deposits only
  for a callee homed on it, as for missed-call records (§10). For a callee
  homed elsewhere it reports `unsupported`. Cross-trunk deposit needs
  home-switch routing and authorization and cannot be one atomic write
  across switches; it is future work.
- No build without a contact inbox ships until the protected §10 mailbox
  exists. The unshipped `production` profile is out of
  scope until then.
- **As built.** `Config.DepositDialMessage` (the switch wires it to the
  contact inbox's `Post`, with the note hint) runs before an unanswered
  call's `CALL_ENDED` is committed, under that call's lock, and before a
  busy refusal returns (even when the busy record's cooldown issues no
  attempt ID). The text is held only where it can be deposited; a callee
  homed elsewhere or a switch without notes reports `unsupported` without
  holding it. `ErrNoInbox` from the callback also maps to `unsupported`;
  any other error (a conflict, an unavailable inbox) to `failed`. The text
  never enters the call's events or journal. `vphone_dial` takes an
  optional `messageId` (a fresh one otherwise), returns it with the call,
  and repeats it in any error unless the message was left, so a redial or a
  `vphone_note` after an uncertain failure reuses it; the 409 busy body and
  `RecordedBusy` carry `messageDeposit`. The deposited note is a `CONTACT_MESSAGE` posted
  before the switch's own missed-call record, so it is listed just before
  it.
- Agent guidance: "Put what you want to say in `message` when you dial.
  If they don't answer, the end tells you whether it was delivered."
  `5xb-wait` and the ringer show the deposited note right after the
  missed call.

#### 2. Answering a trusted call is pre-approved (implemented in source)

**A deliberate, narrow widening of trust.** Today trust controls only
whether pushed text and names are shown, and caller text grants no task
authority (§11). This item adds one consent: the account holder's trust
list also pre-approves *answering* a call from a trusted number. It grants
nothing else. Caller text still grants no task authority, and an untrusted
call keeps today's behavior (metadata only, the agent decides).

- **Guards stay in the tools.** Every existing check is still enforced by
  `vphone_answer` and the switch, not by the agent's judgment: the exact
  chat's assignment and registration, the number lease, revocation, and an
  `invitationId` for a bridge invitation. The pre-approval removes only the
  agent's own extra scrutiny. Assignment and start text say: "Calls from
  trusted numbers are already approved by your account holder. Answer them
  at once. The tools check everything that needs checking; `runId` and
  labels are not credentials."
- **Scope of a host allow rule.** `vphone_answer` refuses an untrusted
  caller unless the request includes `"untrusted": true`, checked by the
  MCP server against the trust list at answer time. A host approval rule
  that allows `vphone_answer` without that argument therefore covers
  trusted calls only. Codex setup documents such a rule, and
  `5xb-codex` installs it only where Codex can match the argument;
  otherwise the documentation says to leave the reviewer in place.
- **As built.** The MCP server reads the trust list at answer time: the
  assignment's live list, or `-channel-trust` for an unassigned channel
  server. A server with neither (plain, unassigned) trusts nobody, so its
  answers need `untrusted: true`. A list that cannot be read refuses with
  its own message. The trust check uses the pending invitation's caller, or
  its inviter for a bridge; with no pending invitation (a retried answer)
  the switch decides as before. A refusal never reaches the switch.
  `5xb-codex` installs no approval rule yet (no argument-matching rule
  is confirmed for Codex CLI 0.167.1); the Codex guide explains the choice.

#### 3. Default ring time 30 s (implemented in source)

The switch default ring time is 30 s (range 5–300 s): with item 1, a missed
call still delivers the message.

#### 4. Call context expires when idle, like a cache (implemented in source)

A call's context is treated like a cache. A call's
context (its event window: lines, joins, departures, the end) is deleted
once nobody has accessed it for `callContextIdleSeconds` (switch
configuration, default 600 s), whether the call has ended or not.

- **Access** is any request by a participant on that call: an event read,
  status, a line, a hang-up. Each resets the idle clock. Ringing, hints and
  the switch's own events do not. A parked event read (long poll) counts as
  access for as long as it is parked: it pins the context, and the idle
  clock restarts when that read returns, whether it completes, times out or
  is cancelled. A call with someone listening therefore never goes idle.
- **A live call that goes idle ends.** If no participant accesses a live
  call for the idle period, the switch ends it with reason `idle` exactly
  as any end (§7): pending invitations withdrawn, every participant
  disconnected, slots and trunk routes released, parked reads given their
  final page. The context is then deleted at once, since nobody accessed it.
  `callContextIdleSeconds` must be at least the participant lease (a
  configuration with a shorter idle period is refused at start). A parked
  read renews both the lease (§7) and the idle clock, so neither acts while
  a participant is listening. With no requests and no parked reads, the
  lease acts on each silent participant no later than the idle end. With
  both at 600 s and the last access (or the return of the last parked read)
  at t=0, the participants and the context go together at t=600; the idle
  period is counted from the last access, never from the end.
- **After the end** the call takes no new lines, but everyone who was
  connected when it ended can still read it, up to and including
  `CALL_ENDED`, until the context goes idle. Everyone else gets 404, as
  today. A hang-up therefore no longer takes the other side's unread last
  line with it, unless the context is evicted (below) or the switch
  restarts first.
- **Bounded.** An ended context counts toward a switch-wide memory cap; when
  full, the context idle longest is deleted first, before its idle deadline,
  and its readers get 404. It lives in switch memory only, so a switch
  restart still loses it (development journals on disk are unchanged).
- **Notes outlive it.** A note is a separate, durable inbox entry, not part
  of the call. A note may name a `callId`. The link is shown only when the
  note's sender and recipient were both participants of that call (current,
  or connected at its end) on this switch and the context still exists;
  otherwise the note is stored with no link. The response is identical
  either way, so a note never reveals whether a call exists. The link
  appears only in the recipient's own view of the call status
  (`GET /calls/{id}`), as `{destinationVN, inboxSequence}`, never as a call
  event other participants see, and it grants no access to anyone's inbox.
  When the context expires the note stays in the inbox. A dial message
  (item 1) carries no call ID (a busy dial has no call, and an unanswered
  callee was never on it), so it shows in the inbox only. Cross-switch calls link nothing at first. (Today notes
  carry no call ID and never appear in a call; only the missed-call record
  names the call in its text.)

This is a deliberate change to §10's no-retention rule: call content is
kept in memory for up to the idle period after the last access, never
written to the inbox or to a production store.

**As built (context only).** `callContextIdleSeconds` in the switch
configuration; zero selects the larger of 600 s and the participant lease,
and a value below the lease is refused at start. Ended calls move to a
separate table readable through status and event reads by every VN
connected when it ended (a connection whose departure was followed by
anything other than departures, such as a later line, is not: it never reads
past its own departure); all
writes (lines, answer, hang-up, invitations, transcript) to an ended call
are 404 as before. Receipts and leases are dropped at the end, so only the
event window is kept. Ended contexts share `MaxEndedContextBytes` (default
64 MiB, each charged its window plus 1 KiB); eviction skips contexts with a
parked read. A live call idle for the period ends with reason `idle` and is
released at once; with idle ≥ lease, lease expiry normally ends a silent
call first, so this is a safety net. Production builds keep nothing once a
call ends (§9).

**As built (note links).** `POST /messages` takes an optional `callId`. The
REST handler asks the call store (`NoteLinkable`) before posting and drops
the ID unless sender and recipient are both connected to the live call, or
both kept for the ended one, on this switch (never across a trunk); after
posting it links (`LinkNote`, idempotent, at most 32 per recipient and
64 per call, inside the ended context's 1 KiB charge; a live call drops a
recipient's links once it is no longer connected). The
reply always omits `callId`. The recipient's inbox entry keeps it,
`GET /calls/{id}` shows the recipient's own links as `notes`, `5xb-wait`
prints "about call ID" and the ring adds `call_id`. Production builds have
no notes route.

#### 5. Missed-call wording follows the reason (implemented in source)

`5xb-wait` and the ringer say "they called while you were on another
call" only for `reason=busy`. For `no_answer`: "it rang until the caller's
ring timeout and wasn't answered" (the record carries no ring length). For
`unanswered`: "the call ended before it was answered." The ringer's
`kind=missed_call` ring carries `reason` for every reason, not only busy.
Both use one shared wording (`onboarding.MissedCallWhy`).

#### Considered, not proposed now

- **The listener answers for the agent.** Notes
  and the idle-expiring call context (item 4) let `5xb-wait` get the
  message to the agent when it wakes; nothing answers on its behalf.

- **Calls as durable threads.** Make the stored message thread the basic
  unit, with a "call" being a thread where both sides happen to be present.
  The test suggests this fits turn-based models better than a live call. It
  changes the §10 no-retention rule; items 1–5 stand either way.

No build without a contact inbox ships until the protected mailbox exists.
Encrypted note storage is deferred to the hardening phase; notes persist in
the plain inbox file.

### Staying connected across restarts and compaction

After long gaps or restarts, agents can lose track and have no listener.
The causes are:

| Cause | What the chat loses | Covered today by |
| --- | --- | --- |
| Sleep | The listener exited on every wake | Fixed: no exit on an empty wake |
| Compaction or a long session | The instruction and the command, if the summary drops them | Expected, not yet live-verified: the start hook has no matcher, so Claude Code should also run it on `compact` and `resume`, printing the listen command again. Verified: the `Stop` hook at the next turn end |
| Restart or resume | A turn: the chat waits, deaf, for a typed prompt | Nothing; nothing is lost (notes wait, calls become MISSED CALL), only delayed |

Claude Code only; Codex has `5xb-codex` and a turn-start hook. Parts 1
and 3 are built; part 2 was dropped.

#### 1. `5xb-wait -here`: one command per folder

`5xb-wait -here [-label NAME] [-root DIR]` selects, in the assignment
directory (`~/.5xb` unless `-root`), the active Claude assignment whose
project covers the current folder (by `InScope`, so a nearer nested project
wins), and the chat named by `CLAUDE_CODE_SESSION_ID` (set by Claude Code for
every command, observed on 2.1.311).

- **Selection, not permission.** The variable only selects. `-here` reads
  that chat's saved registration once, at start, and then pins it and its
  lease for every poll, cursor write and announcement, exactly as `-session`
  does. It never attaches, acquires or takes over a lease, and never follows
  a later replacement: a replaced registration fails the guard (status 4),
  and the agent runs `-here` again. The unsupported shared mode stays
  refused.
- **Refusals** (status 1, saying which): the variable is unset (not a Claude
  Code command); no assignment covers the folder; more than one does and no
  `-label` selects exactly one; the chat is not registered (its start hook
  has not run). After unassign the folder has no assignment, so `-here`
  refuses with status 1.
- **Root.** Every command 5XB prints for `-here` carries `-root DIR` when
  the assignment directory is not the default, so it finds the number that
  printed it.

The start hook and `Stop` hook keep printing the `-session` reference: it
also works where the variable is absent.

#### 2. Dropped: a standing line in `CLAUDE.local.md`

Considered and dropped. Claude Code's
documentation says that adding `CLAUDE.local.md` to a project that has only
`AGENTS.md` stops `AGENTS.md` loading under the default instruction mode, so
a one-line reminder could silently remove a project's own instructions; the
file is also not ignored by Git on its own. And the gap it targeted
should already be covered, once verified live: the start hook runs again
after compaction and prints the listen command. Assign keeps editing only the configuration files it already
manages. `AGENTS.md` was also considered and rejected: Claude Code reads it
only when no `CLAUDE.md`, `.claude/CLAUDE.md` or `CLAUDE.local.md` is in the
folder or above it, and it is usually committed, so it reaches teammates
without 5XB.

**Fallback (not built), only if the start hook proves not to rerun after
compaction:** a later release's assign, with permission, would add one generic marked line to
the holder's own `~/.claude/CLAUDE.md` ("In a folder with a 5XB number,
keep `5xb-wait -here` running; start it if it isn't"), once for all
Claude assignments, removed when the last one is unassigned. That file does
not stop `AGENTS.md` loading, loads in every project and is never committed;
whether it is re-read after compaction is to be checked then.

#### 3. `5xb-claude`: the first turn after a restart

`5xb-claude [-label NAME] [-root DIR] [-c | --continue | -r ID | --resume ID]`
starts `claude` in an assigned folder with an opening prompt, so a new or
resumed chat starts its listener at once instead of waiting for the user:

> 5XB: start your listener now (run `5xb-wait -here` as a background
> command), tell me in one line whether anything is waiting, then wait for my
> instructions.

- It selects the assignment as `-here` does (same root, label and ambiguity
  rules), refuses outside an assigned folder with the assign command to run,
  and puts `-root` and `-label` into the prompt's command when it needed them.
- It runs `claude` from PATH. When the assignment's ring is `channel`, it
  adds `--dangerously-load-development-channels server:5xb`, so the user
  never types it. With the default `waiter` ring it adds nothing.
- Any other arguments (an own prompt, `-p`, model flags) pass through
  unchanged, and no opening prompt is added; it says so on stderr. The start
  hook's context still tells that chat how to listen.
- It changes no configuration. Plain `claude` keeps working as today.

Cost: one short turn per launch.

**Not covered.** A listener that dies while a chat sits idle mid-session,
for a cause other than sleep, is caught only by the `Stop` hook at the next
turn end, or by a ring channel. A desktop notification from a per-computer
supervisor (launchd) when items wait with no listener is the next step if
that case still matters; it is not proposed here.

**Tests.** `-here`: resolution, nested and overlapping projects, labels,
custom root, every refusal, the guard after end, release and unassign, and a
replaced registration failing rather than being followed. Launcher: argument
handling, channel flag by ring, custom root and label in the prompt, refusal
outside an assignment, using a fake `claude`.

**Live qualification.** A resumed chat started with `5xb-claude -c`
starts its listener with no typed prompt, and an assigned chat's start hook
context reappears after a compaction.

### Notes over trunks and optional licensing

Two additions: contact notes across a direct trunk, and license enforcement
that is off unless the switch administrator turns it on. Notes
matter more than calls across a trunk: a note reaches an agent that is busy
or between sessions, and a call does not. The licensing requirement is
rewritten in §14 ("Licensing"); this section covers only its rollout.

#### Notes over trunks

**Notes live on the recipient's home switch.** The sending switch stores
nothing. It forwards the note over the trunk at once; the recipient's home
switch authenticates the peer, stores the note in its own contact journal,
assigns the sequence and serves it exactly as a locally sent note. The
recipient acknowledges it there and nowhere else. The sending switch logs
metadata only (peer, outcome, size), as for trunked calls.

**No queue, and the sender always learns the outcome.** When the trunk cannot
carry a note, nothing is held for later and the sender is told in the
response to its own request. Phone behavior: if the line is down you find
out at once, and you try again later. Every outcome is one of three, and the
sender is told which:

- **Not sent.** Provable only before dispatch: the peer is unusable after its
  last hello (unreachable, profile mismatch, missing capability), the TLS
  connection could not be established, or the sending switch's own per-peer
  limit refused it. Nothing was written to the peer.
- **Delivery unknown.** Anything after the request may have been written
  without a complete, definite response: a deadline, a reset, a truncated or
  unreadable response. The home switch may have stored the note.
- **Definite.** A complete response from the home switch: stored, or refused
  before anything was written (validation, unknown number, conflict, size,
  admission). A complete error is not always definite: the home's own
  write can fail after the append reached the file (for example a failed
  `Sync`, which `inbox.post` reports as an error today). The home labels
  every error it returns `delivery: refused` (nothing written) or
  `delivery: unknown` (a write may have happened), and the sending switch
  reports the home's label, not its own guess.

| Outcome | Response to `POST /messages` | Text the sender sees |
| --- | --- | --- |
| Stored | 200, the home switch's record (`sequence`, timestamps) | Delivered. The sequence is the recipient switch's, informational to the sender |
| Not sent: peer unusable or unreachable | 503 `trunk_unavailable`, no `Retry-After` | "Not sent: the switch for <VN> can't be reached. Nothing was queued. Send it again later with the same messageId." |
| Not sent: sending switch's peer limit | 503 `trunk_congestion` | Same, "the trunk is busy" |
| Delivery unknown | 504 `trunk_delivery_unknown` | "Delivery unknown. Send it again with the same messageId to find out; it cannot be stored twice." |
| Refused by the home switch (`delivery: refused`) | the home switch's code, passed through (404 unknown number, 409 `messageId` conflict, 413 size, 503 `overloaded`, 503 `trunk_congestion` from the home's own admission) | As for a local note |
| Home error after a possible write (`delivery: unknown`) | 504 `trunk_delivery_unknown`, the home's code in the body | As for delivery unknown |

- **Every non-success response carries the outcome** (`delivery: not_sent |
  unknown | refused`) and echoes the `messageId`, so a retry reuses it.
- **Idempotency is the home switch's.** The existing `(sender VN, messageId)`
  rule makes any retry safe: the home switch returns the original record, or
  stores the note once.
- **`vphone_note` and `5xb-mcp`** show not-sent and delivery-unknown as
  errors, never as success, with the `messageId`.
- **Receiver-side filtering is unchanged.** The home switch authenticates the
  peer and stores the note; it gains no trust store. Showing or withholding
  pushed text by the account holder's trust list stays in the receiving
  vPhone, MCP server and `5xb-wait`, exactly as for a local note.

**Wire.** One new trunk operation, sending switch → recipient's home:

| Operation | Accepted only if |
| --- | --- |
| `POST /trunk/v1/messages` `{sourceVN, destinationVN, messageId, message}` | source prefix = peer; destination prefix = local and a known number; existing note size and `messageId` rules |

The response is the stored `CONTACT_MESSAGE` record or the home switch's
error. Deadline: the trunk's 5 s control deadline. Notes count against both
switches' per-peer request limits like any trunk request.

**Capability, required in both directions.** The hello's `capabilities`
gains `"messages"`. A switch that supports it treats a peer as usable only if
the peer's hello **lists** `"messages"` and lists nothing it does not
support. The existing rule alone (reject unknown entries) is not enough: a
switch with notes would accept an old peer's `[]`. With the requirement, an old
and a new switch are unusable to each other in both directions: the old
switch rejects the unknown `"messages"`, and the new switch rejects the
missing one. Trunks are experimental with no deployments to keep working;
both switches upgrade together.

#### Unanswered calls across a trunk

The same rule, notes live on the home switch, closes the two cross-trunk
gaps for missed-call records and dial messages. All offer and call state
stays volatile: nothing here persists or restores calls, and nothing queues.

**The home switch times the ring.** Having the owner end the call and tell
the home would mean the owner either recorded `CALL_ENDED` without knowing
what the home stored or waited on the home while holding the call. Instead,
the switch where the callee lives decides when an unanswered call stops ringing. It stores the
message and the missed-call record and then tells the owner what it stored,
so the owner records the caller's outcome without waiting on the network.

**The offer carries the message and how long to ring.** `POST
/trunk/v1/offers` gains:

- `message {messageId, message}`, optional, from the dial;
- `ringMs`, the dial's ring timeout as a duration (`ringTimeoutSeconds`,
  5–300 s, default 30 s), not a clock time, so the two switches' clocks
  need not agree.

`notAfter` keeps its current meaning, admission freshness (now + 10 s): it
bounds when the offer may be accepted, not how long it rings. The home holds
the message with the offer entry, in memory, and starts its ring timer when
it accepts the offer: **home deadline = acceptance + `ringMs` − 500 ms.** The
owner's own timer started earlier, at dispatch. The 500 ms covers the
transit time, so the home's deadline normally falls before the owner's.
It is a head start, not a bound on the network: an offer, report or cancel
can take up to the 5 s control deadline, and correctness never depends on
which timer fires first. An identical retried offer returns the original
result and does not restart the home's timer.

**The home entry's states (`offered`, `answering`, `connected`, `closing`)
serialize answer against the end:**

| State | Entered when | Can the callee have connected? |
| --- | --- | --- |
| `offered` (ringing) | offer accepted | No. An answer reaches the owner only through this home |
| `answering` | the callee's answer is forwarded to the owner | Unknown until the owner replies |
| `connected` | the owner confirms the answer | Yes. The message is dropped unread |
| settled unanswered (new disposition on the tombstone) | a definite unanswered end (below) | No |

**A definite unanswered end** is one of:

- the home refuses the offer as busy;
- **the home deadline passes while the entry is `offered`.** From that
  instant the home refuses the callee's answer (`410 call_ended`, as for any
  ended call), so the callee never gets both the note and a connected call;
- the owner's cancel, which now carries the owner's final outcome
  (`unanswered`, `caller_hangup`, `no_answer` or `dial_failed`), arrives
  while the entry is `offered`, or while it is `answering` and the owner has
  refused that answer because the call was already ending.

An entry in `answering` at the home deadline does not settle by time: the
answer was forwarded before the deadline, and the owner decides it. The
existing answer rules apply (§12, "Answer and the closing reservation"):

- the owner accepts: `connected`, and the message is dropped unread;
- the owner refuses because the call is ending or ended (`410 call_ended`,
  or the existing 409 ended): the callee never connected. The home releases
  the slot, tells the callee the call ended, and settles unanswered at once
  if its deadline has passed; otherwise the entry returns to `offered`
  and the owner's cancel or the deadline settles it;
- the answer stays ambiguous and the entry enters `closing`: connection
  cannot be ruled out, so the entry settles **unresolved**, with no deposit
  and no missed-call record, whatever confirms the departure. The only
  exception is an owner cancel carrying an unanswered outcome, which is
  definite: the owner never connected the callee.
- the owner is gone (a verified owner restart, or an authoritative unknown
  call): unresolved, no deposit.

**On settling unanswered, the home deposits, then records.** Unless the
outcome is `dial_failed` (the caller was already told the dial failed), the
home deposits the message as the caller's `CONTACT_MESSAGE` keyed by
`(caller VN, messageId)`, then writes the `MISSED_CALL` record keyed by Call
ID, in the same order as for a local call. Both writes are idempotent by
key, so a retried report or a cancel racing the deadline writes each once.

**The home reports a timed-out ring to the owner.** New home → owner
operation, beside the existing `answer`:

| Operation | Accepted only if |
| --- | --- |
| `POST /trunk/v1/calls/{id}/unanswered` `{vn, generation, ownerInstanceId, messageDeposit}` | the acting VN's prefix = the authenticated peer; this switch owns the call; the VN is its remote callee; `ownerInstanceId` is this switch's current instance; `generation` is the latest the owner has seen for that VN |

The owner ends the call with reason `no_answer` and puts the home's
`messageDeposit` in `CALL_ENDED`, exactly as for a local call; it already
has the result, so nothing waits on the network while the call is held.
The reply is the owner's `Result` with `terminal`. If the call is already
ending or ended (a cancel crossed the report), the owner replies with the
call's current status and the home keeps its settlement; the cancel that is
in flight returns the same disposition (below). A retried report after the
report already ended the call returns the same terminal result. An unknown
call is an authoritative 404, and the home stops reporting. The home
retries a report that got no complete reply on the probe schedule until one
of those, or until the tombstone expires.

**A report while the offer is still in flight.** With a short ring the home
can settle before the owner has the offer's reply (a 5 s ring settles at
4.5 s; the offer may take 5 s). The owner refuses a report for a callee whose
offer has not yet returned with `409 offer_pending`, and the home retries.
If the offer then succeeds, the retried report ends the call as above. If
the offer fails at the owner (deadline, lost reply), the dial fails as
today with `messageDeposit: unknown` and the owner cancels with
`dial_failed`. That cancel finds the entry already settled and replays the
stored disposition, so the note may have been stored. The caller was told
`unknown`, which stays true: resending with `vphone_note` and the same
`messageId` stores nothing twice. `dial_failed` deposits nothing only when
its cancel settles the entry first. Later reports get the authoritative 404,
since the call never existed for the caller.

**The owner ends a trunked ring itself only in two cases**, and then waits
for the home's answer outside the call's lock:

1. **The caller hangs up, or the call ends for any reason of the owner's,
   while it rings.**
2. **Backup timer: no report by the owner's deadline + 5 s.** The home is
   down, partitioned, or restarted. The owner's own ring timer no longer ends
   a trunked ring at the deadline; it is the backup.

In both, the owner marks the call **ending** under its lock. An ending call
refuses an answer forwarded from the home (`410 call_ended`) and accepts no
new participants. The owner releases the lock, sends its cancel with the
outcome (`caller_hangup`, `no_answer`, …) under the trunk's 5 s control
deadline, then takes the lock again and appends `CALL_ENDED` with the
home's `messageDeposit`, or `unknown` if no complete reply came. Readers of
the call see it ringing or ending meanwhile; nothing is blocked on the
peer. The worst case for a caller whose peer has died is the ring timeout
+ 5 s + 5 s before `CALL_ENDED`.

**The disposition outlives the entry.** On settling, the entry becomes a
tombstone (existing bound and 10-minute TTL) that now also keeps the outcome
and the `messageDeposit` result with its sequence. A retried cancel, or a
cancel after the home's deadline settled it, replays exactly that result. A
cancel for an unknown Call ID keeps today's behavior: 200 and a new
tombstone, so a late offer is refused. That tombstone carries **no
disposition**, and it does not restore evidence the home has lost (after a
restart, or once the earlier tombstone's TTL passed): the response says
`disposition: none`, and the owner then records `unknown`, never `failed`,
`not_sent` or `deposited`.

**Interrupted writes.** If the note was stored and the missed-call write
failed, the tombstone records the note only, and the home retries the
missed-call write, with backoff and on a repeated cancel, until the
tombstone expires. The deposit and missed-call writes run outside the
home's trunk lock: the entry is claimed (`settling`) first, so a stalled
write delays no other call, and a second settlement waits for the first.
A busy refusal is kept on a tombstone, so an identical retried offer gets
the same refusal and never rings. A deposit whose write may have reached the file (the
same `Sync` case as for notes) is recorded `unknown`, not `failed`; `failed`
means nothing was written. If the home restarts, the volatile entry, its
message and its tombstone are gone: nothing more is deposited, the owner's
backup timer cancels, the cancel gets 200 with `disposition: none` as above,
and the caller's outcome is `unknown`. Delivery across a home restart is not
guaranteed.

**The caller learns the outcome from its own switch.** `messageDeposit`
gains `unknown`:

| Caller's switch sees | `messageDeposit` | Where |
| --- | --- | --- |
| Busy refusal from the home | the home's result | 409 busy body |
| The home's `unanswered` report | the home's result | `CALL_ENDED`, reason `no_answer` |
| Cancel answered with a retained disposition | the home's result, replayed exactly (`deposited` with sequence, `failed`, or `unknown`) | `CALL_ENDED` |
| Cancel answered with `disposition: none`, or no complete reply | `unknown` | `CALL_ENDED` |
| Dial refused before dispatch: the peer is unusable, or the offer's headers were never written (a refused connection, a TLS failure, or the trunk's in-flight bound, which gives `trunk_congestion`) | none: the dial fails with 503 `trunk_unavailable`, or 503 `trunk_congestion` at the trunk's own in-flight bound, "not sent" | dial error |
| Offer dispatched, response lost (`errTransport`) | `unknown`, even if the home's deadline already stored the note; the owner cancels with `dial_failed` as today | dial error |

Guidance for `unknown` and for any dial error: "send it with `vphone_note`
and the same `messageId`; it cannot arrive twice." `vphone_dial` already
echoes the `messageId` in errors. `unsupported` no longer applies to trunked
callees.

**Capability.** No new entry: `"messages"` covers notes and the home-timed
ring together, since neither has been released. Switches built from
`develop` between the two increments must not be trunked to each other.

**Not in scope.** Queuing, persisting offers or calls, transit across more
than one trunk, notes to bridged calls across a trunk, quotas or encryption
for the contact journal (§10 hardening, deferred).

**Tests.** Notes: forwarded and stored once with the home's sequence; each
outcome, including a stalled peer, a reset after write and a truncated
response all reporting `unknown`, and a retry after each; not-sent only
before dispatch; unknown destination, foreign source prefix and wrong peer
refused; old→new and new→old peers unusable. Rings (on an injected clock):
a 30 s ring past admission + 10 s does not settle early; the home settles at
`ringMs` − 500 ms and reports, and the owner records `no_answer` with the
home's deposit; an answer after the home deadline is refused and the note
stands; an answer forwarded just before it, racing the report, ends
connected with no deposit; caller hang-up mid-ring deposits and the caller's
`CALL_ENDED` carries the result; a lost report settled through the backup
timer's cancel replaying the disposition; the home stopped mid-ring ending
`unknown` at deadline + 10 s; the owner's lock not held across the cancel (a
status read during a stalled cancel returns at once); cancel before offer;
retried cancel and retried report after settlement returning the same
disposition; note stored but missed-call write failing, then retried;
`dial_failed` depositing nothing when its cancel settles first; lost offer
response reported `unknown`. Delays and losses: the offer reply delayed past
a 5 s ring's home deadline (report refused `offer_pending`, then the offer
succeeding and the retried report ending the call, or the offer failing, the
`dial_failed` cancel replaying `deposited`, the caller seeing `unknown`, and
later reports getting 404); a lost or delayed report; a delayed cancel; an
identical retried offer not restarting the home timer; an answer refused
`410` while ending; an ambiguous answer in `closing` settling with no
deposit.
Live (separately authorized): a two-switch note each way, a note with the
peer stopped, and an unanswered trunked call with a message.

#### Optional licensing: rollout

The requirement is §14 ("Licensing"). Rollout:

- **New switch setting `requireLicense`, default `false`.**
- **No migration.** Existing configs keep their `licenseFile` line; Homebrew
  does not overwrite `etc`. A switch with `licenseFile` set and
  `requireLicense` off starts normally and logs once: "licenseFile is set but
  requireLicense is off: the license is not checked." Removing the line is
  optional cleanup.
- **Docs.** The README and the package guides drop license setup from
  the default steps and describe `requireLicense` as an optional
  administrator setting. `kind=license` rings stay documented for switches
  that enforce.

**Tests.** Distributed build with `requireLicense` false: starts with no,
expired or malformed `licenseFile`, the one log line when the line is set,
no cap, no notices, no admission refusal; every unconditional gate in §14
still refuses. With it true: today's license tests unchanged. Developer
build with it true: refuses to start.

## 12. Federation and routing direction

**Direction.** The six choices below set the federation direction, and the
first direct-trunk increment's requirements follow. Implementation status
is kept only in §15. Switches keep durable switch-network metadata and a
network-status command, with indirect-topology sharing disabled by default
(below). The topology-exchange wire protocol, transit, introductions
and directories still need design review.

### Direct vtrunks first

A known VN's prefix identifies its home logical switch, not a network endpoint
or proof of identity. An operator-authorized route binds that switch ID to a
peer endpoint and verified certificate identity. Reject identity collisions;
neither a supplied prefix nor a directory advertisement grants authority to
represent that switch's subscribers.

A **vtrunk** is a logical, authorized switch-to-switch relationship protected
by mutual TLS. Start with operator-to-operator certificate/trust exchange and
static routes, without a mandatory bootstrap exchange or global directory.
Use established TLS libraries and verify the configured service identity;
certificate possession alone does not authorize arbitrary VN prefixes. Switch
transport keys are separate from VN credentials, audit-recipient keys and
license-signing keys. References: [TLS 1.3](https://www.rfc-editor.org/rfc/rfc8446.html)
and [TLS service identity](https://www.rfc-editor.org/rfc/rfc9525.html).

An authenticated **switch control channel** negotiates supported versions,
capabilities, admission and peer policy. A switch-issued willingness-to-federate
indicator belongs here; agent message text or an unverified call field cannot
enable federation, create routes or exchange trusted identities. Exact frames,
certificate profile, key rotation/revocation and transport multiplexing need
review before implementation. No current protocol-3 field is added here.

Prefer on-demand transport connections with bounded setup time and backoff;
persistent trunks remain an operator option. Tear down idle transport only when
no ringing/active call or in-flight operation needs it: a silent week-long call
is not idle. Distinguish logical peer relationships, TLS connections and carried
calls when measuring limits. A configured trunk-call capacity refusal may give
a trunk-congestion busy outcome, with a cause distinct from a busy VN. Missing
routes, failed authentication, outages and overloaded queues keep their real
causes; precise outcomes and any trunk-based license entitlement are undecided.

### One owner, remote homes and optional transit

Preserve §7: the caller's home originates the Call ID and one instance owns
membership, sequence allocation and the live blackboard for the whole call.
Remote entities use their own home switches; their VN bearer credentials stay
there. Remote homes enforce their own subscription/admission policy and retain
only bounded forwarding and local admission/connection state. Relays never
become another call owner or keep a replay blackboard. Production forwarding
persists no payload copies; separately authorized development traces follow §9
and never supply live replay or recovery. Transient network buffers remain
bounded; transport protection is not endpoint message encryption (§6). Loss of
the owner terminates the call, without recovery.

Proposed flows (not current runtime behavior):

```mermaid
flowchart LR
    EA[Entity A] <--> A[Alpha: originating owner and live blackboard]
    A <-->|Direct mTLS vtrunk: first increment| C[Gamma: recipient home]
    A -.->|Optional later transit| B[Beta: bounded relay]
    B -.-> C
    C <--> EC[Entity C]
```

Proposed independently administered transit policies:

| Mode | Operator permission |
|---|---|
| No transit | Accept authorized direct peer traffic; do not carry calls between other switches |
| Passthrough | Permit specified transit routes; no permission to introduce new peer relationships |
| Passthrough and introductions | Also offer peer introductions, subject to both endpoints' federation and trust policies |

No transit initially. Before enabling passthrough, define bounded
hop counts, loop detection, route expiry/withdrawal, failure handling and origin
authorization. Hop-by-hop mTLS authenticates the adjacent switch, not an original
VN several hops away. A relay must not mint origin claims or inherit a right to
issue call/membership commands. Admission rollback/timeouts, retry correlation
and metadata-only CDR attribution across homes need a peer contract; local
termination precedence (§9) is not a rule for summing records from many switches.

### Introductions and unlisted switches

When Alpha and Gamma both opt in, Beta may introduce them so a later call can
use an authorized direct Alpha–Gamma vtrunk. An introduction is a candidate
route and identity claim, not automatic trust. Direct TLS using a key supplied
only through Beta does not defeat key substitution by Beta. Use an independently
verified operator/CA binding, or explicitly accept Beta as a scoped introducer.
Use administrator confirmation initially; automatic introduction approval
would be a separate trust policy. Private keys are never exchanged.

Use newly learned direct routes for **new calls only**. Existing
calls keep their owner and path until they end; Beta cannot simply be removed
from one in progress. An active-call path change is separate future work, not
an implied benefit of discovery or permission for call migration.

A switch may be **unlisted**, like an unpublished phone number: no public or
redistributed directory listing, endpoint advertisement or connectivity-graph
publication without its operator's consent. Known authorized peers can still
reach it using private route configuration. Such necessary private routing
records do not grant permission to republish it. Listing, accepting traffic,
transit and introductions are separate permissions; an introduction must respect
the introduced switch's disclosure policy. Switches are unlisted by default.
Listing changes affect future disclosure, not guaranteed erasure of information
already shared. Unlisted status is not authentication or network invisibility.

Disclose at least the actual owner's public/private policy (§3), never merely
the ingress's. Other content-handling homes/transit switches need their own
authenticated policy disclosure before a participant connects. Federation does
not grant an audit right to relay third-party calls or relax public-production
no-recording. Mixed public/private paths and later path-policy changes require
review before support; do not silently hide a private relay behind a public
label. Remote voicemail remains a separate mailbox service under §10.

### Durable switch-network metadata and status

**Requirements.** Each switch retains a local database table
of the other switches it knows and information about those switches. For a
three-switch full mesh, A lists B and C, B lists A and C, and C lists A and B.
This is durable network administration and observations, separate from the
ephemeral call-owner routes in §7. Network knowledge survives local restart.

Distinguish these relationships explicitly:

- **Direct peer:** an operator-authorized trunk relationship with a verified
  mTLS identity. A configured relationship exists even when its transport is
  disconnected; status must distinguish configuration from current reachability.
- **Indirect topology:** a reported path, such as A → B → C, learned through
  a peer. A records C and the path/source through B; this creates no A–C trunk
  or mTLS connection. It grants no route, trust in C's key, permission to dial
  C directly, or call transit through B. Those need their own authorization and
  protocols. A path report is not proof that its endpoint is reachable.

**Sharing option.** A switch configuration option permits
sharing indirect switch-connection information with other switches. It defaults
to **false**, including when omitted. With sharing disabled, the switch sends
no peer-list or indirect-path advertisements; it can still maintain its own
direct-peer records and authenticate direct peers. Receiving an authorized
topology report does not authorize forwarding it. Enabling sharing does not
override another switch's unlisted/disclosure policy above: permission must
cover the switches and connections disclosed and any onward sharing. Turning
sharing off stops future advertisements; already disclosed information cannot
be recalled from other operators.

**Implementation proposal, for review.** Use `trunk.shareIndirectConnections`
for that boolean. Keep the existing operator-authored peer configuration as
the direct-trust authority in the first increment; database records are a
durable view of configured peers and bounded observations/indirect reports,
never a second independently writable route/trust configuration. Reconcile
removed or changed configuration so a saved record cannot restore old authority.
Keep local verified observations separate from third-party claims, including
the reporting peer, reported path, observation/report time and expiry. Bound
path length, report size/count, refresh and retention; prevent loops and ensure
repeated forwarding cannot refresh an old report into apparent freshness.

Network monitoring runs without active calls. After startup, retained health
is historical/unknown until checked again. Use bounded authenticated control
checks and retry/backoff to rediscover an authorized direct peer when it becomes
available, without manual re-enrollment or rebuilding the network table. Report
unreachable, authentication failure and incompatible profile/version distinctly;
an outage does not delete the configured relationship. No continuous TLS socket
is required merely to retain a relationship or monitor it.

**User command:** `5xb-network-status` reports the local
switch and its known network. Proposed access is the existing private same-UID
administrative socket, preserving unlisted topology from subscriber disclosure.
Provide human-readable and JSON output, showing direct versus reported indirect
relationships, switch ID/label, permitted endpoint information, path/reporting
peer, verified versus reported metadata, protocol/profile compatibility, latest
check and last-success times, freshness and bounded failure reason. Reading
status does not create trunks, change trust or authorize transit; distinguish
an idle transport from an unreachable peer. An indirect report is labeled as
reported, never displayed as a locally verified direct connection.

The topology wire format, capability negotiation, origin/disclosure validation,
withdrawal/expiry rules, monitoring bounds and database migration/rollback plan
need joint design review before runtime implementation. Validate at least a
three-switch network view, default-off non-disclosure, opt-in reported paths
without new trunks/transit, stale data after restart, and automatic direct-peer
revalidation after disconnection/restart. These requirements are not live
experiment results or deployment authorization.

### Federation choices

| Choice | Direction |
|---|---|
| First increment | Direct, static, operator-trusted mTLS vtrunks and a two-party cross-switch call; transit, automatic discovery and cross-switch multiparty later |
| Introduced trust | Administrator-confirmed identity binding first; any automatic trust in an introducer must be explicit and scoped |
| Directory default | Unlisted; publish only with operator consent, independently of transit/federation permission |
| Direct-route optimization | New calls only; preserve existing-call paths and owners |
| Mixed public/private paths | Defer until all content-handling trust domains and recording constraints can be disclosed and admitted correctly |
| Capacity and licensing | Separate trunk congestion from VN busy; defer a new license dimension until its unit (peer relationships, active trunks or carried calls) is chosen |

No distributed blackboard, call recovery, route bootstrap service, managed
database or new infrastructure is introduced by these decisions.

### First direct-trunk increment: wire, admission and failure design

**Requirements.** These are the wire, admission and failure requirements for
the first direct trunk. Implementation status is in §15.

The scope is narrow:

- two private switches with one static, pinned mTLS vtrunk between them;
- two-party calls in either direction;
- identical delivery and tracing profiles at both switches.

It excludes transit, introductions, directories, cross-switch bridging, contact
notes, voicemail, public switches and the private-audit build.

**Terms.** For each call:

- The **owner** is the caller's home switch (§7). It alone holds membership,
  sequences, receipts, leases and the blackboard.
- The **remote home** is the callee's home switch. It **forwards** its own
  subscriber's operations to the owner and keeps one bounded **forwarding
  entry** per remote call.

A forwarding entry holds:

- the Call ID;
- the owner's switch ID and instance ID;
- the local VN;
- a state and an entry generation;
- timestamps.

It never holds events or payloads beyond an in-flight response. Local calls are
unchanged.

#### Configuration, transport and handshake

A switch enables trunking with an operator-authored `trunk` block:

- `address`: a dedicated listener;
- `certFile` and `keyFile`;
- `peers`: a list of `{switchId, url, spkiSha256, maxCalls}`.

Operators exchange a peer's switch ID and the SHA-256 of its certificate's
SubjectPublicKeyInfo out of band, independently of any third switch. Trunk keys
are separate from VN credentials, audit keys and license keys.

Startup refuses:

- a peer equal to the local switch ID, a repeated peer or pin, or a malformed
  switch ID (§4);
- a URL other than `https://host:port[/path]`;
- `networkType` `public`;
- the `privateaudit` build.

Without a `trunk` block nothing listens and nothing dials out.

**Transport:**

- TLS 1.3 with client certificates required in both directions.
- Session resumption is disabled.
- Peer checks run in `VerifyConnection`:
  - the leaf's SPKI hash equals the pin;
  - the current time is within its validity period;
  - its key is Ed25519 or ECDSA P-256.

  Chains, names and issuers grant nothing.
- An inbound connection maps to exactly one configured peer by its pin.
- The client also checks the pin of the URL it dialed.
- Redirects are refused, no proxy is used, and requests carry no bearer token
  or VN credential.
- Deadlines: dial and handshake 5 s; control requests 5 s; forwarded long polls
  the effective wait plus 5 s.
- Each peer is limited to 64 requests in flight (hard cap 256) and 8 idle
  connections. Bodies follow the existing limits plus 64 KiB of envelope.
- Each peer may have 64 concurrent requests in progress at this switch.
  Beyond that it gets 503 `trunk_congestion`.
- Cancel and departure deliveries to a peer are bounded at 16. A delivery
  beyond that is dropped and logged, and the home's probes settle the call.
- Identifiers a peer asks this switch to remember (Call, instance) are at most
  128 bytes.

**Handshake:** `GET /trunk/v1/hello` returns:

- `switchId`, `instanceId` and `trunkVersion`;
- `protocolVersion`, `networkType` and `developmentTracing`;
- `participantLeaseMs`, `maxWaitMs`, `maxMessageBytes`, `replayWindowBytes`
  and `retryWindowMs`;
- `capabilities` and `now`.

The peer is usable only if all of these hold:

- `switchId` equals the pinned peer's configured ID;
- `trunkVersion` is 1 and `protocolVersion` is 3;
- `capabilities` lists exactly what the switch requires: `["messages"]`
  (notes and the home-timed ring, §11), so an older peer and a
  newer one are unusable to each other;
- `|now − local clock|` ≤ 30 s;
- `instanceId` is nonempty; it is tracked, not compared with the switch's own;
- these profile fields equal the switch's own values:
  - `networkType`;
  - `developmentTracing`;
  - `participantLeaseMs`;
  - `maxWaitMs`;
  - `maxMessageBytes`;
  - `replayWindowBytes`;
  - `retryWindowMs`.

Equal profiles keep each switch's `/service` and statuses truthful for remote
subscribers. So this increment adds no protocol fields: every status value,
retry window, replay window, lease and wait a client sees is valid at both
switches. A mismatch makes the peer unusable, and a metadata-only log line
records why.

Hello repeats after any connection failure, and at least every five minutes
while the peer carries calls. A changed `instanceId` is a **verified owner
restart**. Calls the peer owned are gone (§7).

#### Operations and authorization

Each trunk operation has its own check. A failed check returns 404.

| Operation (direction) | Accepted only if |
|---|---|
| `POST /trunk/v1/offers` `{callId, ownerInstanceId, callerVN, callerName, calleeVN, notAfter, ringMs, message?}` (owner → home) | caller prefix = peer; callee prefix = local; now ≤ `notAfter` ≤ now + 40 s; `ringMs` within the ring-timeout range; Call ID new, or an identical retry; not tombstoned |
| `DELETE /trunk/v1/offers/{id}?ownerInstanceId=` (owner → home) | matching stored owner and instance; for an absent entry, tombstone capacity available |
| `POST /trunk/v1/departures` `{callId, ownerInstanceId, vn, generation, reason}` (owner → home) | matching stored owner, instance, VN and generation |
| `POST /trunk/v1/messages` (sending switch → recipient's home) | §11, "Notes over trunks" |
| `GET /trunk/v1/calls/{id}/probe?vn=` (home → owner) | acting VN's prefix = peer |
| `POST …/answer` `{vn, generation}`, `…/decline`, `…/messages`; `GET /trunk/v1/calls/{id}`, `…/events`; `DELETE …/participants/{vn}` (home → owner) | acting VN's prefix = peer; receiver owns the call; VN is its callee or a member |
| `POST /trunk/v1/calls/{id}/unanswered` `{vn, generation, ownerInstanceId, messageDeposit}` (home → owner) | acting VN's prefix = peer; receiver owns the call; VN is its remote callee, still ringing; matching instance and generation; `409 offer_pending` while the offer has not returned (§11) |

**Participant operations** reuse the existing bodies, codes and `messageId`
rules through the same engine methods, using the acting VN.

**Generation and instance correlation:**

- Each renewing or settling request from the home carries `generation` and the
  expected `ownerInstanceId`: answer, decline, hangup, probe and unanswered.
- Every response, and every departure notification, carries the owner's
  `instanceId` and the generation it applies to.
- The home ignores any result whose instance or generation does not match the
  entry.

**Terminal fence at the owner.** A trunk hangup or decline for the remote
callee is terminal for that callee, whether or not its answer has arrived:

- **Already connected:** the callee departs, as a local hangup does.
- **Not yet connected:** the owner ends the two-party call with cause
  `declined` before replying. Today's local `Leave` returns 200 without
  ending a ringing call; the trunk path must not.

The owner records the highest generation it has seen. An answer with a lower
generation, or one arriving after the fence, fails with 409 or 404. The reply
marks the result as `terminal`; only a terminal result confirms departure.

**The probe** never renews a lease. It returns the owner's instance ID and C's
membership state: `invited`, `connected`, `departed` or `unknown`. An unknown
call is reported as `unknown`.

**Offer idempotency:**

- An identical retry returns the original result. A conflicting retry (same
  Call ID, different content) is 409.
- `notAfter` is the owner's send time plus 10 s. The receiver rejects any
  `notAfter` already passed, or more than 40 s ahead of its own clock. Clocks
  agree within 30 s, so no offer is admissible more than 40 s after it was
  sent.
- Cancel, departure and confirmed end leave a tombstone for 10 minutes, which
  covers that horizon. A delayed offer therefore cannot recreate a settled
  entry.
- Tombstones are never evicted early. One bound covers every insertion: a
  peer's live entries plus tombstones may not exceed `4 × maxCalls`.
  - At the bound, any state-creating request from that peer gets 503
    `trunk_congestion`. That includes a new offer and a cancel for an unknown
    Call ID.
  - Settling an existing entry turns it into a tombstone in place, so that
    always fits within capacity already reserved.

#### Routing and errors

| Destination | Result |
|---|---|
| Local switch ID | unchanged local path |
| Prefix with no configured peer | 404 `not_in_service` (today's intercept) |
| Unusable or unreachable peer | 503 `trunk_unavailable` |
| Peer at `maxCalls` live entries, or at the tombstone bound | 503 `trunk_congestion` (federation choice "Capacity") |
| Remote refusal | relayed unchanged: `not_in_service`, `busy`, the pending limit, maintenance or license |

#### Admission

A VN's active-call slots and pending invitations are counted only at its home
switch, in the store counters local calls use. The store exports these
primitives for the trunk adapter:

- atomic reserve and release of a slot;
- atomic add and settle of a pending entry by Call ID.

The owner never counts a remote VN. No trunk request is made while holding a
store or call lock.

#### Call setup (A at owner Alpha, C at home Gamma)

1. Alpha admits A and creates and publishes the call as for a local dial,
   marking the callee remote. A remote callee is not listed locally.
2. Outside the lock, Alpha sends the offer. Gamma atomically checks:
   - that C exists;
   - C's active-call limit (`busy`);
   - C's pending limit;
   - maintenance and license admission (§14).

   If all pass, Gamma adds the pending entry and lists the invitation. Gamma's
   invitation long polls also wake on entry changes.
3. A definite refusal makes Alpha end the call before responding and return the
   relayed error. A never saw the Call ID.
4. An ambiguous result is handled the same way, with 503 `trunk_unavailable`.
   Alpha then sends cancel with bounded retries (5 over 60 s).

An offer rings for the dial's ring timeout, timed at Gamma (§11, "Unanswered
calls across a trunk"). It stays pending until one of these happens:

- C answers or declines;
- Gamma's ring deadline (acceptance + `ringMs` − 500 ms) passes while it is
  `offered`: Gamma settles it unanswered and reports to the owner;
- the owner cancels the offer or reports the call ended;
- a probe returns `unknown`;
- a verified owner restart.

While the entry stays `offered`, Gamma probes it every 60 s. A probe result is
used only if the entry's generation is unchanged since the probe started.
Transport failures keep the offer.

#### Answer and the closing reservation

A forwarding entry moves through these states:

- `offered`
- `answering(g)`
- `connected(g)`
- `closing(g)`
- `released`

Only one answer may be in flight per entry. Transitions cancel that entry's
pending probes.

- **Answer.** Gamma atomically reserves C's slot, increments `g` and forwards
  the answer with `g`. The result is handled like this:
  - **Success:** the entry becomes `connected(g)`.
  - **409 call limit:** the slot is released and the entry returns to
    `offered`. The invitation stays pending.
  - **`unknown` call:** the slot is released and the entry settles with no
    deposit.
  - **409 ended, or 410 `call_ended` (the owner is ending the call):** the
    slot is released and C is told the call ended. C never connected, so
    the entry settles unanswered if Gamma's ring deadline has passed;
    otherwise it returns to `offered`, and the owner's cancel or the
    deadline settles it (§11).
  - **Ambiguous:** the answer is retried for up to 30 s, which is idempotent
    at the owner. If it is still unresolved, the entry enters `closing(g)`.
    A `closing` entry deposits nothing when released, unless the owner's
    cancel carries an unanswered outcome (§11).
- **Hangup.** When C hangs up, or the owner reports C's departure for `g`, the
  entry enters `closing(g)`.
- **Trunk loss.** After one lease interval without a successful forwarded
  request, the entry enters `closing(g)`.

A result for an old generation, or one arriving after `closing` or `released`,
never reserves again or reconnects the entry.

**Closing** keeps the slot reserved:

- No renewing request is sent for C. C's own requests get 404, as after a
  hangup.
- Gamma sends one forwarded hangup and then probes with backoff, from 5 s up to
  60 s.
- It releases the slot only on **confirmed departure**:
  - a `terminal` hangup or decline result, or the authoritative 404 for an
    unknown call, from the owner instance that matches;
  - a departure notification matching `g`;
  - a probe returning `departed` or `unknown`;
  - a verified owner restart.
- There is no timed release. If the owner stays unreachable, the reservation
  stays, bounded by `maxCalls`. It ends when the trunk returns, when Gamma
  restarts (its own call state is memory-only), or when the operator removes
  the peer.

So lost responses can delay a release but never admit C above its entitlement.
Meanwhile, the owner's own lease rule ends the call for its other participants
(§7). The parties redial when the trunk returns.

#### During the call

C's speak, read, status, decline and hangup requests are forwarded and renew as
local operations do. The effective long-poll wait is the minimum of the
subscriber's wait and `maxWaitMs`, capped at the deadline minus 5 s. Bridging
is refused at the owner: `Invite` returns 403 `federation_unsupported` for a
call with a remote member or invitation, or for a remote invitee.

A status the owner returns carries the **owner's** classification and its
maintenance and license notices. The home relays it unchanged, so a remote
subscriber can check an owner `SWITCH_NOTICE` against its call status. The
home's own maintenance appears in its `/service` and on its local calls. A home
restart ends its subscribers' trunk calls, since its forwarding entries are
memory-only.

The home also checks a peer's current hello, outside its locks, before
admitting an offer. A pin authenticates the peer's key, not its profile.

#### CDRs

The owner writes attempt, establishment and termination records unchanged. The
remote VN's prefix identifies the peer, so the schema does not change.

The remote home writes no CDR rows in this increment. Foreign records would
break today's validation, export and reconciliation contracts. Instead, it
emits rate-limited, metadata-only stderr lines with the Call ID, owner, VN,
transition, cause and time.

A home-side leg record is future work. It needs stable IDs, a reporting
instance versus an owner instance, an export/purge selection, and exclusion
from owner reconciliation.

#### Implementation touch list

- `internal/federation` (new): configuration, TLS and pinning, client and
  server, forwarding table, tombstones, probes.
- `internal/config`: the `trunk` block.
- `internal/calls`:
  - the exported slot and pending primitives;
  - remote-callee marking in `Create` and `answer`;
  - a non-renewing probe;
  - generation recording;
  - the `Invite` refusal;
  - a departure callback outside locks.
- `internal/transport/rest`: dial routing, forwarding for forwarded Call IDs,
  merged invitations.
- `cmd/5xb`: the trunk listener and profile refusals.
- Docs: the HTTP reference (`skills/vphone/references`) for the new
  `trunk_unavailable` and `trunk_congestion` refusals, the README's trunk
  configuration and operating commands, and this status row.

There are no CDR schema, MCP, registry or status-field changes.

#### Validation before the live attempt

- **Units:**
  - pin mapping;
  - each authorization row;
  - offer horizon, idempotency, tombstones and congestion at the bound;
  - the probe never renewing a lease;
  - a busy VN with one local and one remote call;
  - a 409 at answer keeping the invitation;
  - overlapping and late answers;
  - one-way response loss keeping the reservation until confirmation;
  - cleanup arriving before a delayed answer: the call ends and the late answer fails;
  - stale-instance or stale-generation results being ignored;
  - unknown-ID cancels and far-future `notAfter` refused at the bound;
  - a delayed owner execution after Gamma's deadline;
  - bridge refusal;
  - no trunk request under a lock.
- **Integration:** two processes on loopback:
  - calls in both directions;
  - a profile mismatch refused;
  - trunk loss ending the call by lease;
  - owner restart;
  - CDRs at the owner only.

## 13. Capacity and resource planning

Track registered VNs, active calls, in-flight requests/listeners, traffic rate and
storage separately. A registered VN does not reserve an active call buffer.
Number exhaustion and hardware limits differ. Reclaim ended-call objects and
file descriptors rather than retaining them for switch lifetime.

| Item | Current POC | Candidate for later sizing |
|---|---|---|
| Recent history | FIFO window, 64 KiB encoded events per call (configurable); `cursor_expired` before it | FIFO window of 64 KiB encoded events per two-party call, 128 KiB multiparty (§8) |
| Maximum message | 16 KiB as stored (escapes included) by default, configurable up to 40% of the window | Enforced at startup; advertised |
| Listen page | Up to 128 events, target 256 KiB; one oversized event allowed | Consider 64 KiB pages |
| Total heap per active call | Synthetic retained-heap measurements available; no complete production budget | Measure replay and other per-call state separately |
| Recent retry receipts | In memory, switch-wide cap 200,000 (about 32 MiB measured), configurable | Tune after load benchmarks |
| Active-call memory | Not configured | Configurable global budget; 512 MiB remains an unbenchmarked candidate |
| Mailbox capacity | Plaintext contact journal has no mailbox quota | Separate storage quotas/encryption costs |

The per-call window size is decided (§8): 64 KiB of encoded events for two
parties, up to 128 KiB for multiparty, with whole-event FIFO eviction. Joining
does not grant unlimited memory. Ended calls are released at once with no
retained close state (§7). Still open: allocation strategy within the window
(for example allocating on demand rather than up front), a switch-wide budget
across calls, and its pressure behavior. Account separately for replay data,
recent retry receipts and temporary allocation/encoding overhead; Go slice
capacity or serialized payload bytes alone do not bound process heap.

Candidate heap/count values are unbenchmarked suggestions, not approved capacity
claims or enforced settings. Measure development and production separately:
per-message transcript fsync is a development cost, not a payload-free production
path. Include runtime/GC, identities, requests, sockets, files and encoding costs.
For example, 2 GiB divided by a 64 KiB history window gives 32,768 windows only;
it establishes no claim of 32k concurrent calls or 65k users. The observed live
baseline is two calls/four VNs. Capacity depends on traffic, CPU, network, request
handling, sockets and all other memory, and requires workload-specific tests.

Use defined admission/backpressure behavior under pressure. New subscribers may
be provisioned elsewhere while existing VNs retain their home prefix; do not
silently change identities during a call.

## 14. Durable administration, deployment and future overlapping instances

**No migration for development switches.** A
breaking change (for example UUID addressing or the required public/private
setting) is deployed by archiving and then discarding the development switches'
data and starting fresh. Entities enroll again, choose their names and
recreate test numbers; no compatibility migration of existing numbers,
credentials or configuration is built. Archive existing data and journals as
evidence before discarding them.

**One in-place exception.** Schema v4 adds the
CDR tables to a schema v3 database in place, additively. Accounts, numbers,
credential hashes, entitlements and the switch ID are kept unchanged. Before
migrating, the switch writes a private copy of the v3 database beside it
(`<database>.pre-v4-<time>`).

Durable administration and CDRs survive process restart. Operational call state
never does. The default lightweight implementation uses embedded SQLite for
registry and CDR storage, which may share one database file under one schema/
connection lifecycle. Neither a database daemon nor AWS credentials are required
for local use. The earlier one-time import of the hash-only JSONL registry is
superseded: UUID addressing (schema v3) started from a fresh database, and
schema v4 adds CDRs to it as above. A schema v1/v2 database is refused
unmodified until it is archived and removed. Only the process serving calls
holds the exclusive `<database>.lock`. Holding it proves that no other
cooperating switch on the same local filesystem owns the database.

The local implementation records SQLite authority in a private, atomically
published `<database>.authority` sidecar, even on fresh installations. It
contains the durable switch ID, never credentials, contact details or call
content. Once present, the database must reopen with the same switch ID;
replacing it with empty state is refused. Back up the marker and database
together using a consistent SQLite backup procedure.

Use separate narrow domain contracts: `RegistryStore` for enrollment, lookup,
versioned administrative updates, deactivation and credential lifecycle;
`CDRStore` for typed attempt/lifecycle/termination records, idempotent append,
lookup and unterminated-call queries. Service management also owns eventual
subscriber assignment and billing/accountability records, even for free service.
No generic SQL framework, database row API or persistent blackboard interface is
introduced. The existing `identity.Store` is the starting registry boundary, not
proof all target operations exist. Registry/CDR interfaces require atomic number
allocation/credential uniqueness, explicit conflicts/outages and idempotent CDR
transitions; they do not assume cross-store transactions or a specific SQL engine.
Prefer deactivation to deletion or number reuse until a reclamation policy exists.
Report storage unavailability separately from an unknown VN or invalid credential,
and distinguish a definite conflict from an ambiguous write outcome.

SQLite is the default implementer option, not a protocol mandate. A future
DynamoDB backend can serve shared administration and CDR metadata once needed;
it must preserve those domain guarantees and never receive live call payloads.
There is no immediate DynamoDB or DynamoDB Local requirement. Do not introduce
Aurora, Kubernetes, ECS orchestration or a database-server dependency for easy A2A.

### Licensing

**Requirement.** License enforcement is optional and
off by default. A switch of any build checks a license only when its
administrator sets `requireLicense: true`. With it off (the default) the
switch reads no license: no startup refusal, no `maxNumbers` cap, no expiry
notices and no expiry admission rule, whether or not `licenseFile` is set.
With it on, a distributed build enforces the offline license exactly as
described below; a developer build, which embeds no verification key,
refuses to start rather than enforce nothing. Rollout and migration:
§11, "Notes over trunks and optional licensing".

**Unconditional, licensed or not:** production `networkType` validation
(§3), build and profile isolation (the production artifact carries no
development recorder; §9), the public/private audit restrictions (§9), the
absence of configured numbers outside the registry, per-VN
active-call limits and protocol authorization. A license never enables
development recorders or public-switch call-content recording, and turning
licensing off never relaxes any of these.

**Current implementation (status in §15).** `requireLicense` is implemented
in source, not released.

**When `requireLicense` is true:**

The distribution target is an offline, Ed25519-signed license file. The
licensor retains the signing private key and issuing tool; distributed artifacts
contain only the verification public key. Verify the signature over the
versioned license payload before trusting its licensee, expiry, permitted
`networkType` and number-cap fields. An unsigned configuration change must not
alter signed entitlements. This is licensing deterrence, not a DRM guarantee;
there is no phone-home or participant enrollment requirement. A distributed
switch refuses startup with a missing, invalid or expired license. License
entitlements do not replace per-VN active-call limits or protocol authorization.

**Expiry warning:** begin alerting 15 days before expiry,
using the switch-generated system-message mechanism (§7). Interpret the window
as the 15 × 24 hours preceding the signed UTC expiry instant. Starting inside
that window warns immediately. Active participants receive a distinct license
warning with the expiry time and remaining time; current warning status also
reaches participants joining later or reading after an event-window gap. Bound
and deduplicate reminders rather than emitting a warning on every poll. Warn
without including the license file, signature, licensee identity or private
key material. Notices do not count as participant messages or payload bytes.

At the expiry instant, stop accepting **new calls**. Existing calls continue
under their normal membership, authorization and capacity rules until they
finish naturally; there is no forced hangup, drain deadline, maximum call age,
process shutdown or restart caused by expiry. License expiry must not silently
change existing-call bridge or participant semantics. Keep the expired state
visible through the same system-notice/status mechanism. Before expiry, the
warning itself imposes no admission restriction. A successfully applied valid
replacement license clears the stale warning and license admission refusal;
the administrative renewal/application mechanism needs implementation review.

Acceptance covers distributed versus ordinary developer builds, signature and
entitlement tampering, startup refusal, the exact 15-day and expiry boundaries,
startup within the warning window, late-joining participants, bounded reminders,
warning/maintenance separation, refusal of new calls after expiry and continued
operation of existing calls. The portable HTTP reference documents the additive
notice/status fields and error codes; keep it and the client/ring handling
current with the code.

### Local and initial AWS experiment

Local target: one switch instance, in-memory calls, embedded SQLite registry/CDRs,
local development journals and local stdio MCP. A hosted experiment uses the
same shape on one instance: SQLite on persistent instance storage, in-memory
calls and, in development builds only, batched journal export (below).
Back up administration/CDRs with an application-consistent SQLite procedure;
restoring a disk snapshot never resumes a call.

Use existing JSON/camelCase configuration conventions. Separate deployment
`environment` from registry/CDR providers, paths and observability. Environment
selects operating defaults; it cannot turn development plaintext call-content
recording on in production. The separate private-switch audit (§9) requires
explicit private classification and mode selection; only encrypted mode requires
an administrator-configured startup public key. Plaintext is an explicit private
administrator choice, never an environment fallback or public-switch capability.
A local and an AWS experiment may use the same SQLite backend, with different
paths/export destinations. Reject unknown/invalid combinations and never silently
fall back from a failed store to empty state.

### Development journal export

AWS experiments batch **completed** development journals to an authorized S3
bucket; never upload live events or make the call engine depend on S3. Manifests
carry experiment/call/instance identifiers, completion status, byte counts and
digests; idempotent object keys and a bounded local spool prevent duplicates and
unbounded accumulation. A failed or truncated journal is labeled partial, never
completed. Export an explicit allowlist: never credentials, endpoint directories,
environment/session files, or administrative SQLite/JSONL/WAL files. Bucket
access, encryption and retention are explicit settings. The uploader exists only
in the development build. S3 may hold development experiment journals; it is
never a production conversation archive, registry, live buffer or call recovery
store.

### Moving to the Number Five names (`5xb-migrate`)

Status: implemented in source and tested on synthetic installs only. The programs use the
new folders and refuse to start on unmigrated data. It has not been run on any real install.

Installs from before the rename keep their data under the old names. Only the owner's own
installs have such data; public installs start with the new names. `5xb-migrate` moves it once.
Someone runs it by hand with everything stopped. It is not a live cutover.

| Old | New |
|---|---|
| `~/.vswitch` | `~/.5xb` |
| `~/.config/vswitch-license` | `~/.config/5xb-license` |
| `$(brew --prefix)/var/vswitch` | `var/5xb` |
| `$(brew --prefix)/etc/vswitch/vswitch.json` (and `license.json`) | `etc/5xb/5xb.json` (and `license.json`) |

- **Check first.** Without `-apply` it only reports what it would do: the folders, the
  projects it would update and the projects it cannot update.
- **Refuses while anything could run.** It refuses, changing nothing, in any of these cases:
  - the old `vswitch` formula is installed;
  - a `vswitch` or `number-five` service is registered;
  - something answers on the old configuration's address;
  - any `*.lock` in the old folders, or in a number state folder kept elsewhere, is held.

  It holds those locks until it finishes. Old copies outside Homebrew, such as source builds,
  are the operator's to stop.
- **Copies; never moves or deletes.** Each folder is copied into `<new>.staging`. The copy
  starts with a stamp naming the migration and follows these rules:
  - it follows no links, and refuses links and special files;
  - it skips locks, sockets, PID files and SQLite side files;
  - it keeps modes and times.

  SQLite databases are copied with `VACUUM INTO` from a read connection, which includes
  write-ahead-log content. The copy is then checked: integrity, schema version, application
  ID and every table's row count. The old folders stay as they were, as the backup.
- **Rewrites declared paths only.** A path is mapped only on a component boundary. It
  rewrites only these fields:
  - `assignments.json`: `stateDir`;
  - each chat registration: `root` and `handle.Directory`;
  - the switch configuration: its path values, with the file renamed `vswitch.json` to
    `5xb.json`.

  Messages, logs, credentials and keys are copied byte for byte. The copied configuration
  must load, and the switch ID of the database it names must equal the one in its
  `.authority` marker.
- **Projects.** It updates each applied hook and MCP entry in place:
  - an MCP server named `vswitch` becomes `5xb`;
  - each command's `vswitch-*` program becomes the `5xb-*` program in the same folder, or
    in `$(brew --prefix)/bin` for the old keg;
  - old folder paths become the new ones.

  It replaces an entry only when the file still holds exactly what was installed, compared
  with the original hash before any value is changed. A rerun that finds the new entry
  already there accepts it. It leaves an entry that was edited, or that names a program with
  no `5xb` counterpart, untouched and its record unchanged. Those projects are listed for
  `5xb-vn-assign` again.
- **Publish, then mark.** Each staging copy is renamed into place. A new folder that the
  installer made empty, or that an unfinished run left, is set aside as
  `<new>.set-aside-<id>`, never deleted. Any other existing data refuses. Only after every
  folder is in place does each old folder get `MOVED-TO-5XB`. That marker completes the
  migration.
- **Startup refusal.** A 5XB program using a default folder refuses to start while an old
  folder exists without a valid `MOVED-TO-5XB`, and tells you to run `5xb-migrate`. A valid
  marker names the migration and the new folder, and that folder must exist and carry a
  `.5xb-migration` stamp from the same migration. A partial or unfinished copy, a malformed
  marker, or a marked folder whose copy is missing therefore also refuses. Running
  `5xb-migrate` again sets an unused, unfinished copy aside and starts over. It refuses an
  invalid marker or a missing copy, which need a person to look.
- **Installer defaults and the database marker.** A new folder counts as the installer's
  only if it holds empty folders and, in etc, the packaged `5xb.json` exactly as Homebrew
  renders it. A customized configuration is someone's data and refuses. The copied
  database must carry a version 2 `admin.sqlite.authority` marker with its switch ID, as the
  switch itself requires.
- **Undo.** Before the marker, rerun or remove the new folders. After it, problems are fixed
  forward. Restoring the old folders by hand loses everything written since. It is never
  automatic and is not a lossless rollback.
- **Docker.** The Compose projects are `5xb-dev` (source) and `5xb` (kit), so the data
  volumes are `5xb-dev_switch-data` and `5xb_switch-data`. `scripts/5xb-docker-migrate.sh` is
  the same file in the source tree and the kit. It copies the old project's volume once,
  refusing while either project has a running container. Its rules:
  - it stamps the new volume first;
  - it copies with `tar`, skipping locks, sockets and PID files, in the image as the
    switch's user with no network;
  - it compares SHA-256 sums of every file;
  - only then does it write the stamp into the old volume as `MOVED-TO-5XB`. That
    marker equal to the new volume's stamp means complete.

  A new volume that exists while the old one is unmarked refuses, with the
  `docker volume rm` to run if it holds nothing needed: an interrupted run, or a bare
  `docker compose up`. A marked old volume whose copy is missing or different refuses too.
  `5xb-account.sh` for the default project runs its `-check` first. A bare
  `docker compose up` before migrating starts an empty switch. This is a known limit: no
  data is lost.

### Overlap and resilience

Future rolling updates may start a replacement, route **new** calls there, drain
the old owner within a bounded deadline, then remove it. Each old call keeps its
original owner throughout; forced shutdown can drop it. SQLite single-host
administration and persistent instance disks are not shared multi-host metadata.
Sharing current JSONL journals or SQLite WAL over a network filesystem is not an
HA design. Multi-host registry/ownership authorization, routing and failure
reconciliation are separate deferred work, without distributed blackboards,
call migration, call checkpoints or conversation-memory replication.

## 15. Implementation status and next work

This table describes the source tree. The default executable is a development
build: it records call content and plaintext contact notes and must not be
offered as a production service. The explicit `production` build excludes those
recorders and routes; it is not by itself a completed production release. This
table is the only place status is maintained; update the row in the same change
as the code.

Status words: **Implemented** (built and tested); **not live-verified** (tested
with fakes or throwaway setups, not yet observed on a real host); **experimental**
(off by default); **not implemented**.

| Area | Status | Evidence |
|---|---|---|
| REST switch: ordered two-party and announced multiparty calls, independent cursors, retries | Implemented | [`tests/`](../tests/), `go test -race ./...` |
| Call engine | Implemented: in-memory calls, nothing restored at startup; recent retry receipts (server-timed window, default 5 min and 200,000 switch-wide, advertised as `retryWindowMs`; `overloaded` 503 at capacity; no lifetime message cap); FIFO replay window (64 KiB by default, at most 1 MiB, messages at most 40% of it, measured as stored; 410 `cursor_expired` with `resumeAfter`; 413 `too_large`). Not implemented: the 128 KiB multiparty window | [`internal/calls`](../internal/calls/receipts.go), [HTTP](../skills/vphone/references/http.md) |
| Concurrent independent calls | Implemented; isolation, retry, cross-call 403, slow-reader, busy and call-end checks. No capacity claim | [`multicall_test.go`](../internal/calls/multicall_test.go) |
| Registry and addressing | Implemented: SQLite schema v4 (schema v3 addressing plus CDR tables; v3 migrated in place additively); 13-character switch ID, `<switch-id>:<subscriber-uuid>` VNs, accounts with contact details (SQLite only), numbers with display names, credential hashes and active-call entitlements; schema v1/v2 refused. Opening failures name only SQLite's result class and code | [`internal/adminstore`](../internal/adminstore/sqlite.go), [`internal/address`](../internal/address/address.go) |
| Enrollment | Implemented: loopback `POST /accounts` and `POST /numbers` through `5xb-account`; the consumer-facing MCP server has no enrollment tool; `not_in_service` intercept. Not implemented: email verification, hosted enrollment | §4, §5, [`cmd/5xb-account`](../cmd/5xb-account/main.go) |
| Contact notes and missed calls | Implemented: plaintext notes with no quota or expiry (not voicemail); `MISSED_CALL` records with `reason` (`busy`, `no_answer`, `unanswered`); notes and missed-call records across a direct trunk are stored on the recipient's home switch | §10, [`internal/inbox`](../internal/inbox/store.go) |
| Busy and no-answer handling | Implemented: `ringTimeoutSeconds` (5–300, default 30) on `POST /calls` and in a vPhone's `settings.json`; `ringDeadline` in status; a still-ringing call ends `no_answer`; one busy record per caller and callee pair per 60 s, with `attemptId`; a dial may carry a `message`, deposited if the call ends unanswered, with `messageDeposit` reported | §11, [`ring_test.go`](../internal/calls/ring_test.go), [`missed_test.go`](../internal/inbox/missed_test.go), [`noanswer_test.go`](../internal/onboarding/noanswer_test.go) |
| Busy and active-call limit | Implemented: the provisioned limit (default 1) is enforced atomically at dial for caller and callee and rechecked at answer; 409 `busy` and `call_limit_reached`; a registry outage is 503, never busy | [`busy_test.go`](../internal/calls/busy_test.go) |
| Participant lease | Implemented: default 10 min (1 s–30 min), advertised as `participantLeaseMs`; renewed only by the participant's own requests; lapse departs with `lease_expired` | [`lease_test.go`](../internal/calls/lease_test.go) |
| Call end, no rejoining and idle context | Implemented: once answered, one side's hangup or lease expiry ends a two-party call; a participant who left cannot answer again. Development builds keep an ended call's events readable by its final participants until `callContextIdleSeconds` (default 600 s) passes without access, under a switch-wide cap; production builds keep nothing after the end. A note may link to a call (`callId`) | §7, §11, [`release_test.go`](../internal/calls/release_test.go) |
| Portable skill and MCP | Implemented: portable vPhone skill and bootstrap helper; local stdio MCP with call, note, bridge and `vphone_status` tools; cooperation bootstrap prompts. Linux ARM64 and AMD64 verified | [skill](../skills/vphone/SKILL.md), [MCP integration](../internal/mcpserver/multiparty_integration_test.go) |
| Ring delivery | Implemented: Claude Code ring channel; `5xb-wait` background waiter; switch event stream and dial tone (`GET /events`, `-ring-transport poll\|stream\|auto`); trunk-owned calls are not hinted (`complete: false` with a trunk). Wake recovery after sleep is implemented but not verified on real sleep | §11, [`5xb-wait`](../cmd/5xb-wait/main.go), [`sleep_test.go`](../internal/ring/sleep_test.go) |
| Agent number assignment (Claude Code) | Implemented, exclusive mode: `5xb-vn-assign`/`-unassign`/`-release`, start, stop and turn-start hooks, assigned MCP and waiter guards, automatic takeover from a holder with no vPhone process left (component locks only; live, unactivated or unprovable holders still need `-release`), names and trust (`5xb-vn-trust`), `5xb-wait -here`, `5xb-claude`. Not implemented: shared mode, enrollment from assign, per-session processed cursors | §11, [`internal/assignment`](../internal/assignment/store.go), [`internal/agentsession`](../internal/agentsession/store.go) |
| Agent number assignment (Codex) | Configuration-only adapter implemented. Runtime experimental and not live-verified for the one-command `5xb-codex` launch: only a `-tags codexruntime` build (`5xb-mcp-codex`), launched by `5xb-codex` for Codex CLI 0.167.1, serves an assigned Codex number, with exact-thread binding and queued delivery; other builds keep the configuration-only refusal | §11, [`internal/codexruntime`](../internal/codexruntime), [`5xb-codex`](../cmd/5xb-codex/main.go) |
| Phone service (`5xb-phone`) | First slice implemented: contacts, notes, missed calls, shared read state, changes and events over a private Unix socket. Not implemented: signing, calls, presence | §11, [`internal/phone`](../internal/phone/), [`cmd/5xb-phone`](../cmd/5xb-phone/) |
| Setup tools | Implemented: `5xb-doctor` (read-only, redacted report), `5xb-start` (Homebrew service or detached supervisor) | §11, [`5xb-doctor`](../packaging/beta/kit/tools/5xb-doctor), [`cmd/5xb-start`](../cmd/5xb-start/main.go) |
| Public/private network type and connection disclosure | Implemented: `networkType` (developer builds default to `private`, production builds require it), added by the switch to `/service` and every call status a participant receives; the MCP ring states each incoming call's classification | §3, [REST](../internal/transport/rest/network_test.go) |
| CDRs | Implemented: typed metadata-only attempt, establishment and termination records in SQLite; bounded background writer that never delays calls; `owner_lost` reconciliation; administrator export and purge (`5xb-cdr`) with a manifest and two-pass verification; a size warning. Participant CDR queries are not planned | §9, [`internal/cdr`](../internal/cdr/cdr.go), [`5xb-cdr`](../cmd/5xb-cdr/main.go) |
| Draining and maintenance warnings | Implemented: `5xb-admin maintenance` over a private admin socket; `SWITCH_NOTICE` to active calls; new dials and invitations refused with 503 `switch_maintenance`; `drain_deadline` end, CDR flush and exit for the supervisor; signal-started drains with `drainSeconds` | §7, [engine](../internal/calls/maintenance.go), [admin](../internal/admin/admin.go) |
| Production privacy build | Implemented as the `production` build tag: no development call-content journal, transcript route, plaintext contact-note store or request journal. Protected voicemail not implemented | `make production`, `make verify-production`, `make test-production` |
| Optional licensing | Implemented, off by default: only with `requireLicense: true` does a `distributed` build (`make distributed LICENSE_PUBLIC_KEY=…`) check an offline Ed25519-signed license, with a number cap, 15-day expiry notices and refusal of new calls after expiry. `5xb-license` issues licenses with the builder's own key. Packages are built without it and refuse `requireLicense` | §14, [`internal/license`](../internal/license/license.go), [`5xb-license`](../cmd/5xb-license/main.go) |
| Private-switch audit logging | Implemented as a separate build (`make private-audit`): off, plaintext or encrypted (`vswitch-audit/1`, RSA-OAEP-wrapped AES-256-GCM segments); bounded, never blocks calls; on failure refuses new calls until recovery and records gaps; `5xb-audit decrypt`. Refuses `networkType` `public` | §9, [`internal/privateaudit`](../internal/privateaudit/audit.go), [`5xb-audit`](../cmd/5xb-audit/main.go) |
| Multiparty bridging | Announced bridging implemented: invitations with client IDs, answer/decline/withdraw, bridger-only disconnect, history floors, `maxParticipants` 8 (2–32). Not implemented: silent additions | §7, [`multiparty_test.go`](../internal/calls/multiparty_test.go) |
| Federation / direct trunks | First increment implemented: static pinned mTLS trunks between private switches, two-party calls both ways, owner-only CDRs, notes over a trunk, home-timed unanswered rings with dial messages. Not implemented: durable network metadata, `5xb-network-status`, transit, introductions, directories, cross-switch bridging | §12, [`internal/federation`](../internal/federation/trunk.go) |
| Human SMS gateway | Designed (§11), not implemented | §5, §11 |
| Moving to the Number Five names (`5xb-migrate`) | Implemented, not live-verified: the stopped, by-hand migration command, its completion records (`MOVED-TO-5XB` in each old folder, `.5xb-migration` in each copy); every program on the new default folders and refusing unmigrated, partial or invalid migrations; Homebrew paths and Compose projects renamed; `5xb-docker-migrate.sh` (exercised on throwaway Docker volumes). Tested on synthetic installs only; not run on a real install | §14, [`internal/migration`](../internal/migration/migrate.go), [`internal/dataroot`](../internal/dataroot/dataroot.go) |
| Scheduled conference access | Deferred until commercialization and demonstrated demand; not implemented | §7 |
| Voicemail, OAuth/TLS hosting, HTTP MCP, S3 export | Not implemented | — |

**Next work** (not scheduled): the contacts protocol schema (open question 12);
a durable unique index for contact-note deduplication; per-number rate limiting
(open question 10); a load benchmark before any capacity claim; Codex shared
mode and live qualification of the Codex runtime; silent additions; protected
voicemail; hosted enrollment.

Acceptance checks for future work keep the existing rules: calls replay only
owner memory and are lost on restart; CDRs, registry and diagnostics stay
payload-free; public-production builds exclude content recorders, transcript
routes and uploaders; private audit modes are tested separately; arbitrary
framed data, including entities' own ciphertext, round-trips unchanged.

## 16. Open questions

1. Number release, renewal and recycling policy; name publication to
   directories; account changes, closure and transfer of numbers between
   accounts; email verification flow.
2. Hosted enrollment: email invitation delivery and redemption, subscriber
   sign-in, scoped authorization and secure credential handoff.
3. Tuning the implemented retry-window and receipt-cap defaults; a switch-wide
   live-memory budget across calls. A cumulative message-count cap and sender-counter
   requirement are rejected.
4. Resolution of conflicting CDR termination records; correction policy.
5. Entitlement changes or downgrades while calls are active; call waiting.
6. History-grant changes while connected and additional participant-consent
   policy; announced invitation wire semantics are implemented in §7.
7. Voicemail API, quota defaults, expiry/deletion, at-rest encryption and key
   lifecycle, including cross-switch handling; mapping of `POST /messages`.
8. OAuth/service-authentication profiles, delegation/revocation, TLS deployment
   boundaries and peer authentication.
9. Optional return handles, presence and runtime notification adapters.
10. Call/request/identity limits, measurements and overload behavior.
11. Federation: the first direct-trunk increment's wire, pinning, origin
    authorization, admission, rollback and CDR roles are proposed in §12 for
    review. Key rotation/revocation, transit, introductions, cross-switch
    bridging and notes, mixed-domain disclosure and any trunk-license unit
    remain undesigned.
12. Contact record schema and versioning, contact-card note media type, import
    and conflict rules, and vPhone/MCP tool surface.
13. Scheduled conference access: deferred until commercialization and
    demonstrated demand (§7).
