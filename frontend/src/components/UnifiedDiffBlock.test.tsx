// Tests for the shared UnifiedDiffBlock component.

import { describe, it } from "node:test";
import { render, screen } from "@solidjs/testing-library";
import { expect } from "@tests/expect";

import { annotateDiffLines, numberDiffLines } from "./diffLines";
import UnifiedDiffBlock from "./UnifiedDiffBlock";
import styles from "./UnifiedDiffBlock.module.css";

describe("UnifiedDiffBlock", () => {
  it("numbers both locations across hunks without counting metadata or newline markers", () => {
    const diff =
      "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -10,2 +20,2 @@\n same\n-old\n\\ No newline at end of file\n+new\n@@ -40 +60 @@\n-last\n+next";
    const located = numberDiffLines(annotateDiffLines(diff))
      .filter((line) => line.oldLine !== null || line.newLine !== null)
      .map((row) => [row.line.text, row.oldLine, row.newLine]);
    expect(located).toEqual([
      [" same", 10, 20],
      ["-old", 11, null],
      ["+new", null, 21],
      ["-last", 40, null],
      ["+next", null, 60],
    ]);
    const { container } = render(() => <UnifiedDiffBlock numbered hideFileHeader diff={diff} />);
    expect(
      Array.from(container.querySelectorAll("[data-line-number]")).map((el) => [
        el.textContent,
        el.getAttribute("data-line-number"),
      ]),
    ).toEqual([
      [" same", "20"],
      ["-old", "11"],
      ["+new", "21"],
      ["-last", "40"],
      ["+next", "60"],
    ]);
  });

  it("fits displayed new locations after an earlier hunk shifts context across a digit boundary", () => {
    const diff =
      "@@ -1,0 +1,10 @@\n" +
      Array.from({ length: 10 }, (_, i) => `+inserted ${i}`).join("\n") +
      "\n@@ -996,3 +1006,2 @@\n before\n-removed\n after";
    const { container } = render(() => <UnifiedDiffBlock numbered diff={diff} />);
    expect(container.querySelector("pre")?.style.getPropertyValue("--line-gutter")).toBe("4ch");
    expect(container.querySelector('[data-line-number="1006"]')).toHaveTextContent("before");
    expect(container.querySelector('[data-line-number="997"]')).toHaveTextContent("-removed");
    expect(container.querySelector('[data-line-number="1007"]')).toHaveTextContent("after");
  });

  it("applies the line-wrap class when enabled", () => {
    const { container } = render(() => <UnifiedDiffBlock diff="+long changed line" lineWrap />);

    expect(container.querySelector("pre")?.className).toContain(styles.lineWrap);
  });

  it("leaves line wrapping off by default", () => {
    const { container } = render(() => <UnifiedDiffBlock diff="+long changed line" />);

    expect(container.querySelector("pre")?.className).not.toContain(styles.lineWrap);
  });

  it("trims transport headers while retaining file metadata", () => {
    const diff = [
      "diff --git a/old.ts b/new.ts",
      "old mode 100644",
      "new mode 100755",
      "similarity index 100%",
      "rename from old.ts",
      "rename to new.ts",
      "index 111..222 100755",
      "--- a/old.ts",
      "+++ b/new.ts",
      "@@ -1 +1 @@",
      "-old",
      "+new",
    ].join("\n");

    render(() => <UnifiedDiffBlock diff={diff} hideFileHeader />);

    expect(screen.getByText("old mode 100644")).toBeInTheDocument();
    expect(screen.getByText("new mode 100755")).toBeInTheDocument();
    expect(screen.getByText("similarity index 100%")).toBeInTheDocument();
    expect(screen.getByText("rename from old.ts")).toBeInTheDocument();
    expect(screen.getByText("rename to new.ts")).toBeInTheDocument();
    expect(screen.getByText("@@ -1 +1 @@")).toBeInTheDocument();
    expect(screen.queryByText("diff --git a/old.ts b/new.ts")).not.toBeInTheDocument();
    expect(screen.queryByText("index 111..222 100755")).not.toBeInTheDocument();
    expect(screen.queryByText("--- a/old.ts")).not.toBeInTheDocument();
    expect(screen.queryByText("+++ b/new.ts")).not.toBeInTheDocument();
  });
});
