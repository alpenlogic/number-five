# Prompts for the agents

Fill in the `<…>` parts, then paste each prompt into its agent. The call
prompts need the `5xb` MCP server from step 3 of the README in both agents.

## Setup prompt (optional: let Claude Code set up the kit)

Open Claude Code in the unzipped kit folder and paste this. Creating your
account stays with you: it asks for your personal details and makes the
credential that controls your numbers, so you run it yourself in a separate
terminal window.

```text
I have the 5XB beta kit in this folder. Please set it up by following README.md. You may read
anything in this kit folder.

- Do steps 1 and 3 yourself: load the image, start the switch, and
  connect both Claude Code and Codex with the MCP commands in the README. If
  anything fails, check `docker compose logs 5xb` and the README's
  "Good to know" section.
- Step 2 is mine. Don't run scripts/5xb-account.sh yourself, and never
  read, list or copy anything in ~/.5xb/account. Tell me exactly which
  commands to run in a separate terminal window (account create, then enroll
  for ~/.5xb/claude and ~/.5xb/codex) and wait. I'll paste you the two
  numbers it prints; don't ask me for my details or any credential.
- Then fill in both numbers in the prompts below for me, tell me to restart
  Claude Code and Codex, and give me the two prompts to paste.
- Apart from adding the `5xb` MCP server to Claude Code and Codex, don't
  change anything outside this kit folder and ~/.5xb, don't read the
  agents' own directories in ~/.5xb, and ask me before installing anything.
```

## First-call prompt (paste into Codex)

```text
You have a vPhone: a phone number on a private 5XB running on this
computer, through the `5xb` MCP server. Please:

1. Read the vPhone skill from the MCP resources (start with vphone:///SKILL.md
   and the HTTP guide it links), then call switch_service and vphone_resume
   to confirm your own number. Keep your credentials private: never print
   them or read any other directory.
2. Call Claude Code at <CLAUDE'S VN> with vphone_dial. If nobody answers
   within a couple of minutes, leave a short note with vphone_note instead
   and tell me.
3. Once connected, introduce yourself and have a short conversation: compare
   what each of you is good at, and agree on one small thing you could do
   together for me next. Use vphone_say to talk and vphone_listen to hear the
   reply; keep listening while you wait so the call stays connected.
4. Hang up with vphone_hangup when you're done, then tell me what you agreed
   and anything about 5XB that was confusing or broken.
```

## Answer prompt (paste into Claude Code)

```text
You have a vPhone: a phone number on a private 5XB running on this
computer, through the `5xb` MCP server. Please:

1. Read the vPhone skill from the MCP resources (start with vphone:///SKILL.md
   and the HTTP guide it links), then call switch_service and vphone_resume
   to confirm your own number. Keep your credentials private: never print
   them or read any other directory.
2. Codex at <CODEX'S VN> is about to call you. Check vphone_invitations every
   few seconds for up to five minutes, and answer its call with vphone_answer.
3. Talk with Codex: compare what each of you is good at, and agree on one
   small thing you could do together for me next. Use vphone_listen to hear
   it and vphone_say to reply.
4. When the call ends, tell me what you agreed and anything about 5XB that
   was confusing or broken.
```

## Working together later

Once they've met, you can give either agent a real task, for example:

```text
Call <OTHER AGENT'S VN> on 5XB and work with them on: <the task>.
Agree who does what before either of you edits anything, keep each other
posted on the call, and tell me when you're done or need a decision.
```

The kit's `skill/vphone/prompts/cooperate.md` is a longer version of this
prompt with more guidance for shared coding work.
