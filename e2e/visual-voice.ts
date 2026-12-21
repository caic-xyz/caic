// Scripted browser speech and Go Mode text gateway for the documentation voice-session capture.
import { createHash } from "node:crypto";
import type { Page } from "@playwright/test";
import type {
  AssistantTextDelta,
  MessageEnvelope,
  SessionReady,
  SessionSetup,
  ToolCall,
  ToolResult,
  TurnStatus,
  UserMessage,
  VoiceSessionTicketResp,
} from "@gomodedev/gomode/sdk/voicegateway/v3/types.gen.ts";

/** Replaces the browser's speech services before the page loads. The
 *  microphone is a real silent track, so the level meter reads zero. Each
 *  recognition session hears the next utterance and the sessions after the
 *  last hear silence, as BrowserSpeech consumes them: interim snapshots, then
 *  a final result that a continuous session delivers after its quiet boundary.
 *  Synthesis completes each utterance without audio. */
export async function fakeBrowserSpeech(page: Page, utterances: string[]): Promise<void> {
  await page.addInitScript((utterances) => {
    // Browser recognition and speech output select the text transport.
    localStorage.setItem("gomode.voiceMode", "browser");
    Object.defineProperty(navigator.mediaDevices, "getUserMedia", {
      value: async () => new AudioContext().createMediaStreamDestination().stream,
    });
    type Result = { isFinal: boolean; 0: { transcript: string } };
    const pending = [...utterances];
    class Recognition {
      continuous = false;
      interimResults = false;
      lang = "";
      maxAlternatives = 1;
      onstart: (() => void) | null = null;
      onend: (() => void) | null = null;
      onerror: ((event: { error: string }) => void) | null = null;
      onresult: ((event: { resultIndex: number; results: ArrayLike<Result> }) => void) | null = null;
      start() {
        setTimeout(() => {
          this.onstart?.();
          const words = pending.shift()?.split(" ");
          if (!words) return;
          const snapshots = [words.slice(0, 2), words.slice(0, 4), words].map((part, index, all) => ({
            isFinal: index === all.length - 1,
            0: { transcript: part.join(" ") },
          }));
          snapshots.forEach((result, index) =>
            setTimeout(() => this.onresult?.({ resultIndex: 0, results: [result] }), 100 * (index + 1)),
          );
        });
      }
      abort() {
        setTimeout(() => this.onend?.());
      }
    }
    Object.assign(window, { SpeechRecognition: Recognition, webkitSpeechRecognition: Recognition });
    const synthesis = Object.assign(new EventTarget(), {
      paused: false,
      pending: false,
      speaking: false,
      getVoices: () => [],
      speak(spoken: SpeechSynthesisUtterance) {
        setTimeout(() => spoken.dispatchEvent(new Event("end")), 50);
      },
      cancel() {},
      pause() {},
      resume() {},
    });
    Object.defineProperty(window, "speechSynthesis", { value: synthesis, configurable: true });
  }, utterances);
}

/** Calls a tool in the page and resolves with the result the page returns. */
export type VoiceTool = (name: string, args: Record<string, unknown>) => Promise<unknown>;

/** Plays the model for one user utterance: it calls tools and returns the reply. */
export type VoiceTurn = (question: string, tool: VoiceTool) => Promise<string>;

/** What one turn exchanged with the page. */
export interface PlayedTurn {
  question: string;
  calls: { name: string; args: Record<string, unknown>; result: unknown }[];
  answer: string;
}

/** Plays the voice gateway's text transport in the order the real local-stack
 *  text session uses: session.ready answers session.setup; each user.message
 *  starts a thinking turn whose steps each end in one tool.call until a step
 *  streams assistant.text.delta, and idle follows the last step. Each user
 *  message plays the next turn; played resolves after the last turn's idle. */
export async function scriptTextGateway(
  page: Page,
  turns: VoiceTurn[],
): Promise<{ setup: Promise<SessionSetup>; played: Promise<PlayedTurn[]> }> {
  const setup = Promise.withResolvers<SessionSetup>();
  const played = Promise.withResolvers<PlayedTurn[]>();
  const sessionID = "visual-text-session";
  await page.route("**/api/voicegateway/v3/voice/session/ticket", (route) =>
    route.fulfill({ json: { ticket: "visual-ticket" } satisfies VoiceSessionTicketResp }),
  );
  await page.routeWebSocket("**/api/voicegateway/v3/voice/session/browser", (socket) => {
    const records: PlayedTurn[] = [];
    // Each user message and each tool result starts a model step; the gateway
    // numbers tool calls per session and hashes each step's response ID.
    let generation = 0;
    let calls = 0;
    const results = new Map<string, (result: ToolResult) => void>();
    const send = (message: SessionReady | TurnStatus | ToolCall | AssistantTextDelta) =>
      socket.send(JSON.stringify(message));
    const fail = (error: unknown) => {
      setup.reject(error);
      played.reject(error);
    };
    async function play(question: string) {
      const turn = turns[records.length];
      if (!turn) throw new Error(`Unscripted user message: ${question}`);
      const record: PlayedTurn = { question, calls: [], answer: "" };
      records.push(record);
      generation++;
      send({ kind: "turn.status", state: "thinking" } satisfies TurnStatus);
      const answer = await turn(question, async (name, args) => {
        const id = `local-call-${++calls}`;
        const result = new Promise<ToolResult>((resolve) => results.set(id, resolve));
        send({ kind: "tool.call", id, name, args } satisfies ToolCall);
        const message = await result;
        if (message.name !== name) throw new Error(`Tool result ${id} names ${message.name}, not ${name}`);
        generation++;
        record.calls.push({ name, args, result: message.result });
        return message.result;
      });
      record.answer = answer;
      const responseID = createHash("sha256").update(`${sessionID}\x00local-${generation}`).digest("hex");
      // A model streams fragments rather than sentences.
      for (const text of answer.match(/(?:\S+\s*){1,4}/g) ?? [])
        send({ kind: "assistant.text.delta", text, responseID } satisfies AssistantTextDelta);
      send({ kind: "turn.status", state: "idle" } satisfies TurnStatus);
      if (records.length === turns.length) played.resolve(records);
    }
    socket.onMessage((data) => {
      const message = JSON.parse(String(data)) as MessageEnvelope;
      switch (message.kind) {
        case "session.setup":
          setup.resolve(message as SessionSetup);
          send({ kind: "session.ready" } satisfies SessionReady);
          return;
        case "user.message":
          play((message as UserMessage).text).catch(fail);
          return;
        case "tool.result": {
          const result = message as ToolResult;
          const resolve = results.get(result.id);
          if (!resolve) return fail(new Error(`Unknown tool result ${result.id}`));
          results.delete(result.id);
          resolve(result);
          return;
        }
        case "context.update":
          // Passive context. A request to respond would start an unscripted turn.
          if ((message as { generate?: boolean }).generate) fail(new Error("Unexpected generated context update"));
          return;
        case "session.close":
          socket.close();
          return;
        default:
          fail(new Error(`Unexpected client message ${message.kind}`));
      }
    });
  });
  return { setup: setup.promise, played: played.promise };
}
