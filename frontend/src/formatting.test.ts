// Tests for shared formatting utilities.

import { describe, it } from "node:test";
import { expect } from "@tests/expect";

import {
  formatByteRatio,
  formatBytes,
  formatCost,
  formatCostShort,
  formatElapsed,
  formatPercent,
  formatTokens,
  staleStateColor,
  stateColor,
  toolCallDetail,
  trimPathPrefix,
} from "./formatting";

describe("formatPercent", () => {
  it("drops the fraction at or above 100%", () => {
    expect(formatPercent(42.34)).toBe("42.3%");
    expect(formatPercent(0)).toBe("0.0%");
    // Rounding to one decimal reaches 100.0, which must not print a fraction.
    expect(formatPercent(99.96)).toBe("100%");
    expect(formatPercent(100)).toBe("100%");
    expect(formatPercent(812.4)).toBe("812%");
  });
});

describe("formatTokens", () => {
  it("scales to the largest unit that keeps a token count readable", () => {
    expect(formatTokens(1_000_000_000)).toBe("1Gt");
    expect(formatTokens(1_500_000_000)).toBe("1.5Gt");
    expect(formatTokens(999_000_000)).toBe("999Mt");
    // Three significant digits escalate across a unit boundary instead of
    // printing 1000Mt.
    expect(formatTokens(999_900_000)).toBe("1Gt");
    expect(formatTokens(15_000_000)).toBe("15Mt");
    expect(formatTokens(500_000_000)).toBe("500Mt");
    expect(formatTokens(1_500)).toBe("1.5kt");
    expect(formatTokens(15_000)).toBe("15kt");
    expect(formatTokens(999)).toBe("999t");
  });
});

describe("formatCost", () => {
  it("separates an exact zero from a cost below one cent", () => {
    expect(formatCost(0)).toBe("$0");
    expect(formatCost(0.004)).toBe("<$0.01");
    expect(formatCost(1.234)).toBe("$1.23");
  });

  it("drops whole dollars' cents", () => {
    expect(formatCost(200)).toBe("$200");
    expect(formatCost(30.3)).toBe("$30.30");
    expect(formatCost(30.34)).toBe("$30.34");
  });
  it("preserves negative cost corrections", () => {
    expect(formatCost(-0.004)).toBe(">-$0.01");
    expect(formatCost(-1.75)).toBe("-$1.75");
  });
});

describe("formatCostShort", () => {
  it("keeps three significant digits", () => {
    expect(formatCostShort(2993.82)).toBe("$2.99k");
    expect(formatCostShort(915.05)).toBe("$915");
    expect(formatCostShort(47.56)).toBe("$47.6");
    expect(formatCostShort(8.39)).toBe("$8.39");
    expect(formatCostShort(17_340)).toBe("$17.3k");
    expect(formatCostShort(1_250_000)).toBe("$1.25M");
  });

  it("carries rounding into the next unit", () => {
    expect(formatCostShort(999.6)).toBe("$1k");
    expect(formatCostShort(99.96)).toBe("$100");
  });

  it("keeps cents below one dollar and the sign of corrections", () => {
    expect(formatCostShort(0.38)).toBe("$0.38");
    expect(formatCostShort(0.004)).toBe("<$0.01");
    expect(formatCostShort(-1761.85)).toBe("-$1.76k");
  });
});

describe("formatBytes", () => {
  it("formats resident memory using binary units", () => {
    expect(formatBytes(2_097_152)).toBe("2.0 MiB");
  });

  it("keeps a fractional byte visible until an amount reaches ten", () => {
    expect(formatBytes(0.5)).toBe("0.5 B");
    expect(formatBytes(750.5)).toBe("751 B");
    expect(formatBytes(1_537)).toBe("1.5 KiB");
  });

  it("reports an absent amount without a decimal", () => {
    expect(formatBytes(0)).toBe("0 B");
  });
});

describe("formatByteRatio", () => {
  it("states the unit once, in the total's scale", () => {
    expect(formatByteRatio(30 * 2 ** 30, 32 * 2 ** 30)).toBe("30 / 32 GiB");
    expect(formatByteRatio(512 * 2 ** 20, 32 * 2 ** 30)).toBe("0.5 / 32 GiB");
    expect(formatByteRatio(0, 1024)).toBe("0 / 1.0 KiB");
  });

  it("keeps the used unit when the total is unknown", () => {
    expect(formatByteRatio(512 * 2 ** 20, 0)).toBe("512 MiB / —");
  });
});

describe("formatElapsed", () => {
  it("formats process age in whole seconds", () => {
    expect(formatElapsed(90_000)).toBe("1m 30s");
  });
});

describe("stateColor", () => {
  it("uses green for busy task states", () => {
    const busyStates = ["pending", "branching", "provisioning", "starting", "running"] as const;

    for (const state of busyStates) {
      expect(stateColor(state)).toBe("var(--color-state-active-bg)");
    }
  });

  it("uses the teardown tint for stopping and purging", () => {
    expect(stateColor("stopping")).toBe("var(--color-state-stopping-bg)");
    expect(stateColor("purging")).toBe("var(--color-state-stopping-bg)");
  });

  it("keeps distinct failure and attention states", () => {
    expect(stateColor("crashed")).toBe("var(--color-state-crashed-bg)");
    expect(stateColor("failed")).toBe("var(--color-state-failed-bg)");
    expect(stateColor("waiting")).toBe("var(--color-state-waiting-bg)");
  });

  it("mixes stale states toward danger", () => {
    expect(staleStateColor("running")).toBe(
      "color-mix(in srgb, var(--color-state-active-bg) 75%, var(--color-danger))",
    );
  });
});

describe("toolCallDetail", () => {
  it("uses backend-generic agent descriptions", () => {
    const input = { description: "Review the diff" };
    expect(toolCallDetail("Agent", input)).toBe("Review the diff");
    expect(toolCallDetail("subagent", input)).toBe("Review the diff");
  });

  it("names a Monitor watch by its description, else its command", () => {
    expect(toolCallDetail("Monitor", { description: "test results", command: "tail -f log" })).toBe("test results");
    expect(toolCallDetail("Monitor", { command: "  tail -f log" })).toBe("tail -f log");
  });

  it("summarises file tools across harness input keys", () => {
    expect(toolCallDetail("Read", { filePath: "/home/user/src/caic/frontend/src/formatting.ts" })).toBe(
      "/home/user/src/caic/frontend/src/formatting.ts",
    );
    expect(toolCallDetail("Read", { file_path: "/workspace/main.go" })).toBe("/workspace/main.go");
    expect(toolCallDetail("read", { path: "gomode/docs/SERVER_LIBRARY.md" })).toBe("gomode/docs/SERVER_LIBRARY.md");
    expect(toolCallDetail("Write", { filePath: "/workspace/out.txt" })).toBe("/workspace/out.txt");
    expect(toolCallDetail("NotebookEdit", { notebook_path: "/workspace/analysis.ipynb" })).toBe(
      "/workspace/analysis.ipynb",
    );
    expect(
      toolCallDetail("edit", {
        path: "gomode/docs/SERVER_LIBRARY.md",
        edits: [{ oldText: "a", newText: "b" }],
      }),
    ).toBe("gomode/docs/SERVER_LIBRARY.md");
  });
});

describe("trimPathPrefix", () => {
  it("strips a matching start directory on a path boundary", () => {
    expect(trimPathPrefix("/home/user/src/caic/frontend/src/formatting.ts", "/home/user/src/caic")).toBe(
      "frontend/src/formatting.ts",
    );
    expect(trimPathPrefix("/home/user/src/caic/main.go", "/home/user/src/caic/")).toBe("main.go");
  });

  it("keeps paths outside the start directory, root paths, and relative paths", () => {
    expect(trimPathPrefix("/home/user/src/caic-other/main.go", "/home/user/src/caic")).toBe(
      "/home/user/src/caic-other/main.go",
    );
    expect(trimPathPrefix("/home/user/src/caic/", "/home/user/src/caic")).toBe("/home/user/src/caic/");
    expect(trimPathPrefix("/etc/hosts", "/")).toBe("/etc/hosts");
    expect(trimPathPrefix("/etc/hosts", "")).toBe("/etc/hosts");
    expect(trimPathPrefix("frontend/src/formatting.ts", "/home/user/src/caic")).toBe("frontend/src/formatting.ts");
  });
});
