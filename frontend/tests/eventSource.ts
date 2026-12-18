// Stands in for the browser EventSource with its ready-state constants, so stream owners see the states a browser reports.
import { vi } from "./expect";

export class FakeEventSource extends EventTarget implements EventSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSED = 2;
  readyState: number = FakeEventSource.OPEN;
  readonly withCredentials = false;
  onerror: ((this: EventSource, ev: Event) => unknown) | null = null;
  onmessage: ((this: EventSource, ev: MessageEvent) => unknown) | null = null;
  onopen: ((this: EventSource, ev: Event) => unknown) | null = null;
  // EventTarget implements these; EventSource narrows their listener types.
  declare addEventListener: EventSource["addEventListener"];
  declare removeEventListener: EventSource["removeEventListener"];

  constructor(readonly url: string) {
    super();
  }

  close = vi.fn(() => {
    this.readyState = FakeEventSource.CLOSED;
  });

  // fail reports a transport error the way a browser does: CONNECTING while it
  // reconnects natively, CLOSED after a non-200 response.
  fail(state: typeof FakeEventSource.CONNECTING | typeof FakeEventSource.CLOSED) {
    this.readyState = state;
    this.onerror?.call(this, new Event("error"));
  }
}
