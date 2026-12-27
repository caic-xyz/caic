// Tests that the alert announces its message, places its recovery actions, dismisses, and collapses technical details.
import { afterEach, describe, it } from "node:test";
import { cleanup, fireEvent, render, screen, within } from "@solidjs/testing-library";
import { expect, vi } from "@tests/expect";
import Alert from "./Alert";

describe("Alert", () => {
  afterEach(cleanup);

  it("announces the message with its recovery actions", () => {
    const onRetry = vi.fn();
    render(() => (
      <Alert
        error={{ text: "Could not load the diff. Offline.", details: null }}
        actions={<button onClick={onRetry}>Retry diff</button>}
      />
    ));
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Could not load the diff. Offline.");
    fireEvent.click(within(alert).getByRole("button", { name: "Retry diff" }));
    expect(onRetry).toHaveBeenCalledOnce();
    expect(within(alert).queryByRole("button", { name: "Dismiss error" })).not.toBeInTheDocument();
  });

  it("dismisses on request", () => {
    const onDismiss = vi.fn();
    render(() => <Alert error={{ text: "Could not stop the task. Busy.", details: null }} onDismiss={onDismiss} />);
    fireEvent.click(screen.getByRole("button", { name: "Dismiss error" }));
    expect(onDismiss).toHaveBeenCalledOnce();
  });

  it("keeps technical details collapsed until opened", () => {
    render(() => <Alert error={{ text: "Could not show this page. Boom.", details: "Error: boom\n    at render" }} />);
    const details = screen.getByText("Technical details").closest("details");
    expect(details).not.toHaveAttribute("open");
    expect(details).toHaveTextContent("at render");
  });
});
