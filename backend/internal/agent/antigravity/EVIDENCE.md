# Antigravity protocol evidence

## ACP recordings

The agy 1.5 recordings in `testdata/*.jsonl` are `record-trace --local`
recordings with `gemini-3.8-flash`: read/edit/command, a failed read, two
prompts in one session, and a resumed process with agy 1.5.9, and a native
delegation and a compaction with agy 1.5.14 at low effort. The delegation
recording continued past the prompt response to the parent's wake-up.
`testdata/native-subagent-model.jsonl` is a container `record-trace` recording
with agy 1.6.1 and `gemini-helium` at the default `high` thought level.

The agy 1.5 recordings ran with HOME holding only
`~/.gemini/antigravity-cli/antigravity-oauth-token`, so no user instructions
or skills reached the model. The agy 1.6.1 recording ran with the host's
`~/.gemini` mounted, and none of its records reads user instructions or
skills. agy reports the account's subscription tier at `_meta.antigravity.tier`
in the `authenticate`, `session/new`, and `session/resume` results;
`record-trace` replaces it with `{"name":"Example Tier","id":"example-tier"}`.
No recording holds a `session/load` result.

`live_test.go` passed in an md container with agy 1.5.14, `gemini-3.8-flash`,
and an invalid `GEMINI_API_KEY` in the environment. The mounted
`~/.gemini/AGENTS.md` reaches the model, so a turn can include a failed read of
a missing workspace `AGENTS.md`.

## Sign-in and sessions

agy reports `agentInfo.version` as its release. Without an `authenticate`
request, ACP offers the Gemini API catalog; `oauth-personal` selects the
sign-in, whose `model` values match the base IDs `sortModels` derives from
`agy models`.
`thought_level` holds the selected model's efforts. `session/resume` echoes
`sessionId`, replays no transcript, and resets the model to agy's default. The
ACP session ID is the conversation ID under
`~/.gemini/antigravity-cli/conversations`, so a stream-json conversation
resumes over ACP. agy starts ACP-registered MCP servers at `session/new` and
opens them with `server/discover`.

An md container receives the Google sign-in only as
`~/.gemini/antigravity-cli/antigravity-oauth-token`, which md shares with the
host. Without that file, `authenticate` with `oauth-personal` fails with
JSON-RPC error -32603. A `GEMINI_API_KEY` in the container does not replace the
sign-in. Model discovery runs over `agy acp` (`initialize` → `authenticate` →
`session/new`) and reads `session.Models.AvailableModels`.

agy 1.5.14 stores the token in the OS keyring unless a detector selects the
file: an SSH variable (`SSH_TTY`, `SSH_CLIENT`, `SSH_CONNECTION`), a container
(`/.dockerenv`, or `docker`, `containerd` or `kubepods` in `/proc/1/cgroup`),
no usable D-Bus session bus, Termux, or WSL. Each keyring save, such as an
hourly refresh, deletes the token file, so one host run in keyring mode signs
out every container. In the disassembly, `saveTokenWithExistingFileState`
calls `purgeTokenStorage` on the file storage after `writeKeyring` succeeds.
genai's antigravity provider sets `SSH_CONNECTION` by default. agy reads the
SSH variables elsewhere only for interactive sign-in, the clipboard, and
terminal detection.

## Tool calls

agy echoes each live prompt as `user_message_chunk`. Tool calls start
`in_progress` with `rawInput` and agy's `name` and `args` extensions, and end
`completed` with `rawOutput.output` or `failed` with no error detail. agy
1.5.14 can announce a failed call as a `tool_call` with status `failed` and
send no update. It adds a required `toolSummary` argument to each tool and
removes it before the MCP `tools/call`. A prompt that asks for empty arguments
can make the model omit it. agy then rejects the call before it announces it
and reports the error as agent text. ACP titles every file tool `File <path>`
with kind `read` or `edit`, so a `write_file` call would read as an edit, and
every other tool `Run <name>`. An `edit_file` call either replaces one
`Target` or lists several in `Edits`. Skills live under
`~/.gemini/antigravity-cli/skills`. Prompt responses carry turn usage;
`usage_update` reports context occupancy only. A probe confirmed native image
prompts. An invalid API key reports its error as an `agent_message_chunk`
ending in `end_turn`.

## Quota exhaustion

agy 1.5.24 and 1.5.25 report a subscription quota refusal only as agent
text, with no JSON-RPC error, `_meta`, or dedicated stop reason. Two task logs
show one `agent_message_chunk` that holds the whole notice, `"\n⚠ Individual quota
reached. Please upgrade your subscription to increase your limits. Resets in
1h25m8s.\n"`, directly followed by the prompt response with `end_turn`. When
the quota was exhausted before the turn's first model call, the response has
no `usage`; after a tool call, it reports the earlier calls' usage. The agy
binary holds `RESOURCE_EXHAUSTED` and `individual quota reached`, which suggests
that agy flattens a structured upstream error into this text.
`testdata/quota-exhausted-excerpt.jsonl` is minimized from both logs.

A step agy runs without a prompt can hit the quota too. In a task log, a
prompt ended on the notice while a `run_command` ran in the background. 35 s
later, a `tool_call_update` completed the command, and 0.7 s after that agy
sent the notice again. No `usage_update`, prompt response, or other record
followed. `testdata/quota-woken-excerpt.jsonl` is minimized from that log.

## Compaction

agy advertises `compact` in `availableCommands`. In `testdata/compact.jsonl`,
a first prompt runs `seq 1 3000` and ends with `usage_update` `used` 16925.
During `/compact`, agy sends no prompt echo, text, or tool update; one
`usage_update` reports 18129, and the response is `end_turn` with usage 2951
input, 14879 cached read, and 299 output tokens. These figures are the
summarization request, not the compacted context: `used` equals the response's
`totalTokens`. The next prompt reports `used` 9134 with no cached read, and its
answer recalls the marker from the first prompt.

agy's changelog in the 1.5.14 binary says `/compact <message>` compacts and
then answers the message, so text after the command is a prompt, not summary
instructions.

agy also compacts automatically, mid-turn, near half of its window. Task logs
with a 1048576-token window show `used` falling from about 525000 to 21000-25000
between two `usage_update`s, with only a thought chunk between them and no
other evidence.

A compaction drops a loaded skill: in `testdata/skill-compact.jsonl`, the
model answers `UNKNOWN` when asked for an entry of the skill's list after the
compaction, and answers correctly once it reads the file again.

## Native subagents

agy delegates with its `invoke_subagent` tool. In
`testdata/native-subagent-joke.jsonl`, ACP reports it as one `tool_call` with
`name` `invoke_subagent`, kind `other`, title `Run invoke_subagent`, and
`rawInput` holding `Prompt`, `Role`, and `TypeName`. A `completed` update
without `rawOutput` follows within 20 ms: it acknowledges the spawn, and the
child runs asynchronously. No `session/update` carries the child's session ID,
tools, end, or report. `send_message` names its child by `Recipient` and
`manage_subagents` by `ConversationIds`; neither ID appears in the spawn. agy
delivers each report to the parent outside ACP and runs a parent step for it;
that step's text is the parent model's own.

Task logs show two orderings. With one child, the parent ended its turn while
the child ran; when the child reported, agy ran a parent step without a
`session/prompt` that streamed `agent_message_chunk` text and a
`usage_update` and sent no prompt response. With 33 children, the parent
stayed in its turn: reports arriving in batches started further steps ("25 of
33 subagents have reported back"), and the turn ended after the last report.
ACP cannot tell these apart. The woken parent step reports no token usage.

The recording's delivered `session/prompt` request lets the wire correlate the
prompt response that settles the card; the smoke replay sends it as the task's
prompt.

Earlier task logs hold `invoke_subagent` `Model` `"inherit"`. In
`testdata/native-subagent-model.jsonl` (agy 1.6.1), the prompt asks for a
model other than the parent's at high effort, and each `rawInput` holds
`"Model":"Gemini Carbon (High)"`. That is a display name: `session/new` lists
it in `models.availableModels` with `modelId` `gemini-4-carbon-high`, and its
`configOptions` list the base model `gemini-4-carbon` ("Gemini Carbon") and
the `thought_level` `high` ("High"). `thought_level` lists only the selected
model's efforts; in each recording they equal the suffixes of that model's
`availableModels` IDs. Some models have no effort variant: their
`availableModels` ID is itself a base ID, as `gemini-pro-orchestrator-neon` is, or
`gpt-oss-120b-medium` in the agy 1.5 recordings. `invoke_subagent` has no effort
parameter; the parent's thoughts say that the model name encodes the effort.
No record reports the model or effort the child ran at.

## Background commands and woken turns

`run_command` takes a required `WaitMsBeforeAsync` (500 to 10000 ms): a
command still running after it continues in the background. ACP reports no
such transition; the call stays `in_progress`. agy's system prompt tells the
model that "the system will automatically notify you with a message when the
command finishes", and its changelog fixes headless runs "exiting before the
agent could respond to a background command that finished after its first
turn". `IsDaemon` marks a command not expected to end, such as a dev server.

In a task log, the model started `make verify && make test` with
`WaitMsBeforeAsync` 10000, said it would report back, and the prompt returned
`end_turn` 18 s later. 13 s after that, a `tool_call_update` completed the
command with `Command exited with code 0.` in `rawOutput.output`. agy then ran
model calls without a `session/prompt`: one ran `git status`, one streamed the
report, and no prompt response followed.

In another task log, such a woken model call started `make fix && make build
&& make verify && make test` with `WaitMsBeforeAsync` 10000, streamed "waiting
for completion", and ended with a `usage_update` 14 s later while the command
still ran.

Each model call ends with a `usage_update`; tool calls follow it when the
model requested any. Across the ACP recordings and task logs, 25 thought-only
calls were followed by a tool call, and 19 calls that streamed text were
followed by the prompt response, a new prompt, the end of the log, or another
woken step, never by a tool call.

## Stream-json history

The stream-json DTOs and `~/src/genai/providers/antigravity/AGENTS.md`
describe agy 1.5.9. A failed tool step ends in state `ERROR` with
`tool_info.error` set and never reaches `DONE`.

`testdata/turn-excerpt.jsonl` comes from genai's `GenSync_session_turn1.ndjson`.
The session ID and temporary workspace path are sanitized. It pins init,
streamed text, DONE-step usage, and the terminal result.
`testdata/cached-tools-excerpt.jsonl` is a minimized recording with sanitized session
IDs and workspace paths. Its init event omits the model.

Tests using the `subagent_info.subagents[].conversation_id` DTO shape are
synthetic protocol cases, not recorded lifecycle evidence.

agy reports `init` once per process. Each turn opens with one root
`user_input` step and ends at the root result. A prompt delivered during a turn
gets its own turn right after the result: 22 of 23 such results in local logs;
an exit followed the other.

Result usage, duration, and turn count include the entire conversation,
including resumed processes. agy sets DONE-step usage once per model call.

Stream-json input accepted only `text` blocks.
