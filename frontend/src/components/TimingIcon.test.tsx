// Tests that equal timing values keep the rendered duration node across upstream recomputes.

import { describe, it } from "node:test";
import { render, screen } from "@solidjs/testing-library";
import { createSignal } from "solid-js";
import { expect } from "@tests/expect";

import type { EventMessage } from "@sdk/types.gen";

import TimingIcon from "./TimingIcon";

describe("TimingIcon", () => {
  it("keeps the duration node when a rebuilt wait map holds the same value", () => {
    const prompt: EventMessage = { kind: "userInput", ts: 1_000, userInput: { text: "go" } };
    const [waits, setWaits] = createSignal<ReadonlyMap<EventMessage, number>>(new Map([[prompt, 1_500]]));
    render(() => <TimingIcon events={[prompt]} userWaitMs={waits()} />);
    const before = screen.getByTestId("timing-duration").firstElementChild;
    expect(before).toHaveTextContent("wait");

    setWaits(new Map([[prompt, 1_500]]));
    expect(screen.getByTestId("timing-duration").firstElementChild).toBe(before);

    setWaits(new Map([[prompt, 3_000]]));
    const after = screen.getByTestId("timing-duration").firstElementChild;
    expect(after).not.toBe(before);
    expect(after).toHaveTextContent("wait");
  });
});
