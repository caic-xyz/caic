// Tests for reusable dropdown keyboard dismissal and focus restoration.

import { describe, it } from "node:test";
import { vi, expect } from "@tests/expect";
import { render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";

import Dropdown from "./Dropdown";

describe("Dropdown", () => {
  it("opens and navigates menu items with arrow keys", async () => {
    const user = userEvent.setup();

    function DropdownHost() {
      const [open, setOpen] = createSignal(false);
      return (
        <Dropdown
          open={open()}
          onOpenChange={setOpen}
          content={
            <div role="menu">
              <button type="button" role="menuitem">
                First action
              </button>
              <button type="button" role="menuitem" disabled>
                Disabled action
              </button>
              <button type="button" role="menuitem">
                Last action
              </button>
            </div>
          }
        >
          <button type="button" onClick={() => setOpen(true)}>
            Open menu
          </button>
        </Dropdown>
      );
    }

    render(() => <DropdownHost />);
    const trigger = screen.getByRole("button", { name: "Open menu" });
    trigger.focus();

    await user.keyboard("{ArrowDown}");
    await screen.findByRole("menu");
    await vi.waitFor(() => expect(screen.getByRole("menuitem", { name: "First action" })).toHaveFocus());

    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: "Last action" })).toHaveFocus();

    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: "First action" })).toHaveFocus();

    await user.keyboard("{Escape}");
    trigger.focus();
    await user.keyboard("{ArrowUp}");
    await vi.waitFor(() => expect(screen.getByRole("menuitem", { name: "Last action" })).toHaveFocus());
  });

  for (const role of ["menu", "group"] as const) {
    it(
      role === "menu" ? "closes a menu on Tab and moves on from its trigger" : "keeps Tab for other content",
      async () => {
        const user = userEvent.setup();
        function DropdownHost() {
          const [open, setOpen] = createSignal(false);
          return (
            <Dropdown
              open={open()}
              onOpenChange={setOpen}
              content={
                <div role={role} data-testid="content">
                  <button type="button">First</button>
                  <button type="button">Second</button>
                </div>
              }
            >
              <button type="button" onClick={() => setOpen(true)}>
                Open
              </button>
            </Dropdown>
          );
        }
        render(() => (
          <>
            <DropdownHost />
            <button type="button">After</button>
          </>
        ));
        await user.click(screen.getByRole("button", { name: "Open" }));
        screen.getByRole("button", { name: "First" }).focus();
        await user.tab();
        expect(screen.getByRole("button", { name: role === "menu" ? "After" : "Second" })).toHaveFocus();
        expect(screen.queryAllByTestId("content")).toHaveLength(role === "menu" ? 0 : 1);
      },
    );
  }

  it("closes on Escape and restores focus to its trigger", async () => {
    const user = userEvent.setup();

    function DropdownHost() {
      const [open, setOpen] = createSignal(false);
      return (
        <Dropdown open={open()} onOpenChange={setOpen} content={<button type="button">Menu action</button>}>
          <button type="button" onClick={() => setOpen(true)}>
            Open menu
          </button>
        </Dropdown>
      );
    }

    render(() => <DropdownHost />);
    const trigger = screen.getByRole("button", { name: "Open menu" });
    await user.click(trigger);
    const action = screen.getByRole("button", { name: "Menu action" });
    action.focus();

    await user.keyboard("{Escape}");

    expect(screen.queryByRole("button", { name: "Menu action" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  });
});
