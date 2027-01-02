// Tests how the keyboard moves through a table: past it in one Tab stop, and between its rows with the arrow keys.

import { afterEach, describe, it } from "node:test";
import { cleanup, render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { For, type JSX } from "solid-js";
import { expect } from "@tests/expect";

import Table from "./Table";

afterEach(cleanup);

function show(row: (name: string) => JSX.Element) {
  render(() => (
    <>
      <Table label="Turns">
        <tbody>
          <For each={["one", "two", "three"]}>
            {(name) => (
              <tr>
                <td>{row(name)}</td>
              </tr>
            )}
          </For>
        </tbody>
      </Table>
      <button type="button">After</button>
    </>
  ));
}

describe("Table", () => {
  it("is one Tab stop whose arrow keys, Home, and End move between rows and stop at the ends", async () => {
    show((name) => (
      <button type="button" tabIndex={-1}>
        {name}
      </button>
    ));
    const user = userEvent.setup();
    const focused = async (keys: string) => {
      await user.keyboard(keys);
      return document.activeElement?.textContent;
    };

    await user.tab();
    expect(screen.getByRole("region", { name: "Turns" })).toHaveFocus();
    expect(await focused("{ArrowDown}")).toBe("one");
    expect(await focused("{ArrowUp}")).toBe("one");
    expect(await focused("{ArrowDown}")).toBe("two");
    expect(await focused("{End}")).toBe("three");
    expect(await focused("{ArrowDown}")).toBe("three");
    expect(await focused("{Home}")).toBe("one");
    await user.tab();
    expect(screen.getByRole("button", { name: "After" })).toHaveFocus();
  });

  it("leaves the keys to scrolling when its rows lead nowhere", () => {
    show((name) => name);
    const down = new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true });
    screen.getByRole("region", { name: "Turns" }).dispatchEvent(down);
    expect(down.defaultPrevented).toBe(false);
  });
});
