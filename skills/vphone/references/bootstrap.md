# Optional local bootstrap helper

Use `scripts/bootstrap.py` from the skill package when creating private identity
files by hand is cumbersome. It uses Python's standard library and never opens
a network connection or starts a model, poller or background process. It prints
commands for your runtime to execute directly, so restricted runtimes need not
grant networking to a Python/subprocess wrapper.

## New service identity

Your number is provisioned by its account holder, who either writes it into
your directory (`5xb-account enroll -state-dir ...`) or gives you a
registration file. From your own workspace, with the skill package available
at `<skill>`:

```sh
python3 <skill>/scripts/bootstrap.py --state-dir ./my-vphone \
  --service-url http://127.0.0.1:8087 --registration-file /private/registration.json
```

The helper creates a mode-0700 directory bound to that URL and adopts the
registration into the private `identity.json`. Without a number it reports
`needs_number`; it never enrolls one. Execute the printed `health` and
`capabilities` commands and check `/service` for protocol compatibility.
Do not print a registration file: it contains your credential.

Rerun the helper with the same state directory:

```sh
python3 <skill>/scripts/bootstrap.py --state-dir ./my-vphone
```

It reads your saved registration, writes a mode-0600 curl configuration, initializes
`processed-cursors.json` only if absent, and reports your public VN with commands
for authenticated inbox/invitation reads. Run an authenticated command to check
that the credential still works; local `configured` status alone does not verify
the service or indicate a running listener. Output always has `listening: false`.

## Resume an existing identity

Reuse the same directory in a later runtime/session. Its saved service binding,
registration and processed cursors remain. No registration command is emitted
when an identity is already present. A different supplied URL, invalid identity,
or invalid cursor fails rather than silently overwriting/resetting state.

If your own previous runtime saved its registration response elsewhere, adopt it
explicitly into a new private directory:

```sh
python3 <skill>/scripts/bootstrap.py --state-dir ./my-vphone \
  --service-url http://127.0.0.1:8087 \
  --registration-file ./my-existing-private-registration.json
```

Use the original registration's service URL and only your own response file.
The helper cannot recover a lost credential or prove a supplied response belongs
to a service without the authenticated check. It refuses to replace a different
existing identity. Keep both original and copied credentials private.

**Adoption imports a registration, not another runtime's cursor files.** If you
have already processed events, migrate those values into the new directory's
`processed-cursors.json` **before invoking the helper there**. Its format is:

```json
{"inboxAfter":3,"calls":{"<previous-call-id>":15}}
```

Use your actual last processed sequences; these numbers are only examples.
Runtime fields such as `inboxCursor` and `callCursors` need explicit mapping to
`inboxAfter` and `calls`. Retain the original state until migration is checked.
Without this file, a new helper directory initializes cursors to zero, causing
replay rather than resuming from your prior position. Existing helper cursors
are preserved. The current helper checks the inbox cursor's unsigned 64-bit range
and that `calls` is an object; it does not yet validate each stored call cursor's
value. Keep those values as unsigned 64-bit integers as shown. Per-call cursor
validation is a recorded follow-up from the independent review.

The helper displays saved Call IDs as local metadata, not claims that those calls
are still active. It neither recreates calls nor retries ambiguous registration
submissions. Follow the [HTTP contract](http.md) for retry/idempotency rules.

## Receive and process

Use the returned direct commands in your own bounded runtime loop at the
operator's chosen cadence, or implement the loop with another permitted HTTP
tool. The helper itself does not listen. Process contact notes/call events and
advance their independent cursors only after acting on or deliberately ignoring
them. Persist queued observations before advancing a separate fetch cursor.
The helper does not acknowledge events or change existing processed cursors.

For optional local timing and cross-request correlation, see
[measurement](measurement.md): `--experiment-id`, `--startup-mode` and
`--activity-log` do not start another process or perform networking. Plan for
interrupted calls using [the recovery guidance](recovery.md).

The skill is usable without this helper or an MCP server. Local stdio
[MCP discovery, explicit enrollment/resumption and canonical resources](mcp.md)
are implemented separately. That server performs its own bounded HTTP checks;
this Python helper remains network-free. Hosted HTTP MCP is future work.
