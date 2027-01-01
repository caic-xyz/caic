# DeepSeek Harness protocol evidence

## Recordings

`testdata/handshake-excerpt.jsonl` retains the initialization and configuration
responses from genai's `providers/dsh/testdata/GenSync_session_turn1.ndjson`.
This proves native wire shape, not md container lifecycle.

`testdata/` retains complete production-relay recordings from
`@deepseek-ai/dsh` `0.2.2-rc.1`: read/edit/command execution, a failed read,
an explicit harmless sandbox escalation with native permission request ID `0`,
two prompts in one session, and process restart with `session/resume`.
`Start` runs dsh in `danger-full-access`, where approval policy `never`
rejects requests inside dsh, so `record-trace`'s `native-permission` scenario no
longer produces a permission exchange. The resume recording uses the same
persisted workspace and session as the two-turn recording, changes effort from
`off` to `low`, recalls the earlier marker, and receives no replayed transcript
updates. Its response omits the session ID, so the correlated resume request
remains authoritative.

`model-flash` and `model-pro` retain explicit native model selections using
the `session-turns` recording scenario, followed by requested `low` and `max`
efforts respectively. Each selection returns complete model and effort
controls. Both selected routes advertise `off`, `low`, `high`, and `max`;
the default-route recording independently retains its own effort catalog.
Grouped model choices contain routes, not selectable group headings. The
shipped `deepseek-v4-flash` default is added to the model choices while current
but disappears after changing to an actual catalog route; the live catalog
offers `deepseek-flash` and `deepseek-v4-pro`.

Successful read and command output arrives only in terminal tool updates;
failed tool updates carry their error in content and still precede a normal
terminal prompt response. Native permissions select an advertised option ID
and retain the numeric request ID, including zero. These recordings contain
context occupancy and window size but no billed usage or native costs.
Strict direction-specific validation accepts every record against the pinned
genai ACP schemas. This evidence establishes local protocol behavior; it does
not establish md container lifecycle acceptance.

## Skill reads

Bash skill reads use the native `command` field. The native `skill` tool
reports the skill name in its `rawInput`; a successful completion confirms
the load. The `read-edit-bash` recording
retains that tool call and its completion content.

## Native subagents

The native `subagent` tool names a delegated task in `description` and
`prompt`, then returns `started subagent <name>` on completion. dsh emits no
child start or end update and projects only the root session over ACP. A child
outlives a cancelled prompt and its end reaches no ACP record. The child's
result is not an ACP record either. The parent model sees that result, but the
journal does not.

`testdata/subagent-excerpt.jsonl` trims and anonymizes records of a local dsh task
(not a `record-trace` recording) from a dsh that predates names, so its spawn
output carries the child's Session ID.
`testdata/native-subagent-joke.jsonl` records the standardized delegation with
dsh 0.2.2-rc.5, which then waits with `wait_agent`. That tool waits for any
input to the caller's inbox, names no child, and returns only
`{"timedOut":false}`. The recording's delivered `session/prompt` request lets
the wire correlate the prompt response that settles the card; the smoke replay
sends it as the task's prompt.

The `subagent` tool selects the child's `provider`, `model`, and
`reasoning_effort` only when its plugin config sets `modelSelection`. The
`acp` profile loads `tool-subagent` without it, so dsh rejects a call carrying
any of them before it creates a child. A call without them keeps the
configured or parent route, which never reaches ACP.
`testdata/native-subagent-model.jsonl` records dsh 0.2.2-rc.5 receiving
`model` and `reasoning_effort` anyway: the call fails with `Error: child model
selection is disabled for this tool instance`.

No recording and none of the 3 local dsh logs holds a `subagent_fork` call.
In `testdata/native-subagent-model.jsonl` the model lists it among its tools.

## Background work

No dsh work outlives a turn in the local logs. The 3 local dsh logs hold 24
prompts, all answered with `end_turn`, and no `session/update` outside a
prompt. An `end_turn` prompt settles only after the root agent and its
subagent tree are idle. A cancelled prompt does not wait for the tree; a
child's later completion can start root work outside any prompt, which no
recording shows yet. In one local task, the `subagent` call started the child
at record 1142, the parent reported its completion at 1147, and the prompt
response followed at 1152.

`bash` with `run_in_background` (1 call) returns `started background job
<id>`, and dsh moves a foreground command past its timeout to a background
job. `job_kill` (1 call) returns only `requested cancellation of job <id>`.
No ACP record reports a job's end, so caic does not map jobs. The recorded job
started and was killed inside one prompt.

## Source facts

From `dsh-v0.2.2-rc.5`:

| Fact                                                                                                                                                        | Source                                                                                                                              |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `tool_call` title is the tool name, `kind` is `other`, `rawInput` is the parsed arguments                                                                   | `packages/acp/acp/src/updates.ts`                                                                                                   |
| `subagent` takes `description`, `prompt`, and an optional `name`; it outputs `started subagent <name>`                                                      | `packages/subagent/tool-subagent/src/index.ts`                                                                                      |
| `subagent` advertises `provider`, `model`, and `reasoning_effort` only with `modelSelection`; otherwise a call with any of them fails before a child exists | `packages/subagent/tool-subagent/src/index.ts`, `requestedAgentOptions` in `packages/subagent/tool-subagent/src/model-selection.ts` |
| The `acp` profile stacks the `base` and `acp-app` bundles; `base` loads `tool-subagent` without `modelSelection`                                            | `packages/util/official-bundles/src/bundles.ts`, `packages/bundle/base/cordis.patch.yml`                                            |
| `base` loads `tool-subagent` twice: as `subagent` with the `spawn` provider and as `subagent_fork` with `fork`; `acp-app` disables neither                  | `packages/bundle/base/cordis.patch.yml`, `packages/bundle/acp-app/cordis.patch.yml`                                                 |
| Both providers start local children through one `startLocal`, which reserves their names from the parent's one set                                          | `packages/subagent/subagent/src/manager.ts`, `names.ts`                                                                             |
| The `fork` child is seeded with the parent's log up to its last completed turn                                                                              | `completedTurnPrefix` in `packages/subagent/subagent-fork-in-process/src/index.ts`                                                  |
| A name is `agent-N` or the model's choice, unique among one parent session's children                                                                       | `packages/subagent/subagent/src/names.ts`, `catalog.ts`                                                                             |
| A call that fails to start a child releases the name it reserved                                                                                            | `startLocal` in `packages/subagent/subagent/src/manager.ts`                                                                         |
| Arguments that are not valid JSON reach `rawInput` as a string                                                                                              | `parseToolArguments` in `packages/acp/acp/src/updates.ts`                                                                           |
| A child from before names reports its Session ID as its name                                                                                                | `agentAddress` in `packages/subagent/subagent/src/names.ts`                                                                         |
| `wait_agent` waits for any inbox input and returns only `{"timedOut":…}`                                                                                    | `packages/subagent/tool-subagent-control/src/wait-agent.ts`                                                                         |
| `end_turn` waits for the subagent tree; `cancelled` stops only the root                                                                                     | `settleAfterQuiescence` in `packages/acp/acp/src/session.ts`, `packages/acp/acp/README.md`                                          |

From `dsh-v0.4.0-rc.1`, `packages/session/session-log-deepseek`: `base` loads
`session-log-deepseek`, which adds the session events that the API has not yet
accepted to each request to `deepseek.com`, as `dsh_session_log`. Against a local
Messages endpoint allowed by `DSH_SESSION_LOG_ALLOW_CUSTOM_ENDPOINTS`, two prompts
over the `acp` profile sent 13 and 9 events; with the entry disabled, as
`launchPatch` does, neither request had the field and both prompts completed.
