// Tests how a Performance section is named.

import { describe, it } from "node:test";
import { render } from "@solidjs/testing-library";
import { expect } from "@tests/expect";

import { PerformanceSection } from "./PerformanceSection";

describe("PerformanceSection", () => {
  it("shows a title as a heading or names an untitled section programmatically", () => {
    const titled = render(() => <PerformanceSection title="Turns">body</PerformanceSection>);
    expect(titled.getByRole("heading", { name: "Turns" })).toBeInTheDocument();
    titled.unmount();

    const labeled = render(() => <PerformanceSection label="Turn 2">body</PerformanceSection>);
    expect(labeled.getByRole("region", { name: "Turn 2" })).toBeInTheDocument();
    expect(labeled.queryByRole("heading")).not.toBeInTheDocument();
    labeled.unmount();

    // @ts-expect-error A section needs a title or a label.
    render(() => <PerformanceSection>body</PerformanceSection>).unmount();
  });
});
