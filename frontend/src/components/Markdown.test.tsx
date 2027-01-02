// Tests Markdown prose rendering, runtime links, CAD model links, code copying, inline Mermaid diagrams, and raw mode toggle.

import { afterEach, describe, it } from "node:test";
import { expect } from "@tests/expect";
import { Route, Router } from "@solidjs/router";
import { cleanup, render, screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal, type Accessor } from "solid-js";

import Markdown, { MarkdownTaskContext } from "./Markdown";
import { MarkdownConversationContext } from "../MarkdownConversationContext";

function renderMarkdown(
  text: string,
  taskContext?: Accessor<string>,
  resolveConversation?: (conversationId: string, taskId: string | null) => string | null,
) {
  return render(() => (
    <Router>
      <Route
        path="/*"
        component={() => {
          const content = () =>
            taskContext ? (
              <MarkdownTaskContext.Provider value={taskContext}>
                <Markdown text={text} />
              </MarkdownTaskContext.Provider>
            ) : (
              <Markdown text={text} />
            );
          return resolveConversation ? (
            <MarkdownConversationContext.Provider value={resolveConversation}>
              {content()}
            </MarkdownConversationContext.Provider>
          ) : (
            content()
          );
        }}
      />
    </Router>
  ));
}

describe("Markdown", () => {
  afterEach(() => {
    cleanup();
  });

  it("keeps soft line breaks within a paragraph and blank lines between paragraphs", () => {
    const { container } = renderMarkdown(
      "# Focus and conflict recovery with fewer moving parts\n" +
        "Simplify conversation focus across gomode, caic, and mddb, make context failures\n" +
        "recoverable, and make conflicting document edits easier to compare and merge.\n" +
        "Prioritize fewer owners and fewer implicit state machines before adding behavior.\n" +
        "Dependency-roll automation is out of scope; pushes remain owner-managed.\n\n" +
        "A separate paragraph.",
    );

    expect(container.querySelectorAll("p")).toHaveLength(2);
    expect(container.querySelector("p")).toHaveTextContent(
      "Simplify conversation focus across gomode, caic, and mddb, make context failures recoverable, " +
        "and make conflicting document edits easier to compare and merge. Prioritize fewer owners " +
        "and fewer implicit state machines before adding behavior. Dependency-roll automation is " +
        "out of scope; pushes remain owner-managed.",
    );
    expect(container.querySelectorAll("br")).toHaveLength(0);
  });

  it("preserves explicit hard breaks and newlines inside fenced code", () => {
    const { container } = renderMarkdown("Two spaces  \nBackslash\\\nLast line\n\n```text\nfirst\nsecond\n```");

    expect(container.querySelector("p")?.querySelectorAll("br")).toHaveLength(2);
    expect(container.querySelector("pre code")?.textContent).toBe("first\nsecond\n");
  });

  it("renders prose, headers, and regular code blocks with copy buttons", async () => {
    const text = "# Heading\n\nSome text.\n\n```python\nprint('hello')\n```";
    renderMarkdown(text);

    expect(screen.getByRole("heading", { name: "Heading" })).toBeInTheDocument();
    expect(screen.getByText("Some text.")).toBeInTheDocument();
    expect(screen.getByText("print('hello')")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy code block" })).toBeInTheDocument();
  });

  it("copies code block contents to clipboard", async () => {
    const user = userEvent.setup();
    let written = "";
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: (str: string) => {
          written = str;
          return Promise.resolve();
        },
      },
    });

    renderMarkdown("```sh\necho 123\n```");

    const copyBtn = screen.getByRole("button", { name: "Copy code block" });
    await user.click(copyBtn);

    expect(written).toContain("echo 123");
  });

  for (const [reason, clipboard, cause] of [
    [
      "is rejected",
      { writeText: () => Promise.reject(new DOMException("Write permission denied.", "NotAllowedError")) },
      "Your browser blocked it. Check the site permissions.",
    ],
    ["has no clipboard API, as over plain HTTP", undefined, "The browser offers no clipboard on this page."],
  ] as const) {
    it(`shows a failed code block copy on its own block when the write ${reason}`, async () => {
      const user = userEvent.setup();
      Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
      renderMarkdown("```sh\necho 1\n```\n\n```sh\necho 2\n```");
      const [first, second] = screen.getAllByRole("button", { name: "Copy code block" });
      if (!first || !second) throw new Error("code blocks not rendered");
      await user.click(second);
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(`Could not copy the code. ${cause}`);
      expect(second.closest("[data-code-block]")).toContainElement(alert);

      await user.click(first);
      await waitFor(() => expect(first.closest("[data-code-block]")).toContainElement(screen.getByRole("alert")));
    });
  }

  it("reports a rejected raw clipboard write", async () => {
    const user = userEvent.setup();
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: () => Promise.reject(new Error("clipboard denied")) },
    });
    renderMarkdown("Source");
    await user.click(screen.getByTitle("Show raw"));
    await user.click(screen.getByTitle("Copy to clipboard"));
    await waitFor(() =>
      expect(screen.getByText("Could not copy the text. An unexpected error occurred.")).toBeVisible(),
    );
  });

  it("reports when the clipboard API is unavailable", async () => {
    const user = userEvent.setup();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    renderMarkdown("Source");
    await user.click(screen.getByTitle("Show raw"));
    await user.click(screen.getByTitle("Copy to clipboard"));
    expect(screen.getByText("Could not copy the text. The browser offers no clipboard on this page.")).toBeVisible();
  });

  it("renders Mermaid diagrams inline and allows toggling to source code", async () => {
    const user = userEvent.setup();
    const text =
      "Overview diagram:\n\n```mermaid\nsequenceDiagram\n    participant Alice\n    participant Bob\n    Alice->>Bob: Hello\n```";

    renderMarkdown(text);

    // Mermaid compilation under coverage can exceed Testing Library's one-second default.
    const toggleBtn = await screen.findByRole("button", { name: "Show code" }, { timeout: 10_000 });
    const diagram = screen.getByRole("img", { name: "Mermaid diagram" });
    expect(diagram).toBeInTheDocument();
    expect(diagram.innerHTML).toContain("<svg");
    expect(diagram.style.display).toBe("");
    expect(toggleBtn).toBeInTheDocument();

    // Toggle to source code
    await user.click(toggleBtn);
    expect(diagram.style.display).toBe("none");
    expect(screen.getByText(/Alice->>Bob: Hello/)).toBeVisible();
    expect(toggleBtn).toHaveTextContent("diagram");

    // Toggle back to diagram
    await user.click(toggleBtn);
    expect(diagram.style.display).toBe("");
    expect(toggleBtn).toHaveTextContent("code");
  });

  it("copies Mermaid source code when copy button in toolbar is clicked", async () => {
    const user = userEvent.setup();
    let copiedText = "";
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: (str: string) => {
          copiedText = str;
          return Promise.resolve();
        },
      },
    });

    const text = "```mermaid\ngraph TD;\n  Start --> End;\n```";
    renderMarkdown(text);

    await screen.findByRole("button", { name: "Show code" }, { timeout: 10_000 });
    const copyBtn = screen.getByRole("button", { name: "Copy code block" });
    await user.click(copyBtn);

    expect(copiedText).toContain("Start --> End;");
  });

  it("gracefully falls back to code block when Mermaid diagram is invalid", async () => {
    const text = "```mermaid\nthis is invalid mermaid\n```";
    const { container } = renderMarkdown(text);

    await waitFor(() => expect(screen.getByText("this is invalid mermaid")).toBeVisible(), { timeout: 10_000 });
    const diagram = container.querySelector<HTMLElement>("[data-mermaid-diagram]");
    expect(diagram).not.toBeNull();
    expect(diagram?.style.display).toBe("none");
    expect(diagram?.innerHTML).toBe("");
  });

  it("recovers from incomplete streamed diagrams and restores diagrams after raw mode", async () => {
    const user = userEvent.setup();
    const [text, setText] = createSignal("```mermaid\nflowchart LR\nA[\n```");
    render(() => (
      <Router>
        <Route path="/*" component={() => <Markdown text={text()} />} />
      </Router>
    ));
    await waitFor(() => expect(screen.getByText(/A\[/)).toBeVisible());
    setText("```mermaid\nflowchart LR\nA[Complete] --> B[Rendered]\n```");
    await screen.findByRole("button", { name: "Show code" });
    expect(screen.getByRole("img", { name: "Mermaid diagram" }).querySelector("svg")?.textContent).toContain(
      "Complete",
    );
    await user.click(screen.getByRole("button", { name: "raw" }));
    expect(screen.queryByRole("img", { name: "Mermaid diagram" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "rendered" }));
    expect(screen.getByRole("img", { name: "Mermaid diagram" }).querySelector("svg")?.textContent).toContain(
      "Rendered",
    );
  });

  it("hides source code and shows diagram placeholder initially to prevent flicker", () => {
    const text = "```mermaid\ngraph TD;\n  A --> B;\n```";
    const { container } = renderMarkdown(text);

    const diagram = container.querySelector<HTMLElement>("[data-mermaid-diagram]");
    const source = container.querySelector<HTMLElement>("[data-mermaid-source]");
    expect(diagram).not.toBeNull();
    expect(source).not.toBeNull();
    expect(diagram?.style.display).not.toBe("none");
    expect(source?.style.display).toBe("none");
  });

  it("draws a diagram on mount without a placeholder once its type has loaded", async () => {
    const first = renderMarkdown("```mermaid\ngraph TD;\n  First --> Diagram;\n```");
    await screen.findByRole("button", { name: "Show code" }, { timeout: 10_000 });
    first.unmount();

    renderMarkdown("```mermaid\ngraph TD;\n  Second --> Diagram;\n```");
    expect(screen.getByRole("img", { name: "Mermaid diagram" }).querySelector("svg")?.textContent).toContain("Second");
  });

  it("stops observing the width of diagrams that leave the document", async () => {
    const observed = new Set<Element>();
    class FakeResizeObserver implements ResizeObserver {
      private target: Element | null = null;
      observe(target: Element) {
        this.target = target;
        observed.add(target);
      }
      unobserve() {
        this.disconnect();
      }
      disconnect() {
        if (this.target) observed.delete(this.target);
      }
    }
    const original = window.ResizeObserver;
    window.ResizeObserver = FakeResizeObserver;
    try {
      const user = userEvent.setup();
      const diagram = (node: string) => `\`\`\`mermaid\nflowchart LR\n${node} --> End\n\`\`\``;
      const [text, setText] = createSignal(diagram("First"));
      const { unmount } = render(() => (
        <Router>
          <Route path="/*" component={() => <Markdown text={text()} />} />
        </Router>
      ));
      const expectOnly = async (node: string) => {
        const el = screen.getByRole("img", { name: "Mermaid diagram" });
        await waitFor(() => expect(el.querySelector("svg")?.textContent).toContain(node));
        expect([...observed]).toEqual([el]);
      };
      await expectOnly("First");
      setText(diagram("Second"));
      await expectOnly("Second");
      setText("No diagram");
      expect([...observed]).toEqual([]);
      setText(diagram("Third"));
      await expectOnly("Third");
      await user.click(screen.getByRole("button", { name: "raw" }));
      expect([...observed]).toEqual([]);
      await user.click(screen.getByRole("button", { name: "rendered" }));
      await expectOnly("Third");
      unmount();
      expect([...observed]).toEqual([]);
    } finally {
      window.ResizeObserver = original;
    }
  });

  it("toggles raw markdown text when raw button is clicked", async () => {
    const user = userEvent.setup();
    const text = "# Heading\n\nParagraph.";
    const { container } = renderMarkdown(text);

    expect(screen.getByRole("heading", { name: "Heading" })).toBeInTheDocument();

    const rawBtn = screen.getByRole("button", { name: "raw" });
    await user.click(rawBtn);

    expect(container.querySelector("pre")?.textContent).toBe(text);
    expect(screen.queryByRole("heading", { name: "Heading" })).not.toBeInTheDocument();

    const renderedBtn = screen.getByRole("button", { name: "rendered" });
    await user.click(renderedBtn);

    expect(screen.getByRole("heading", { name: "Heading" })).toBeInTheDocument();
  });

  it("routes in-app markdown links when MarkdownTaskContext is provided", async () => {
    renderMarkdown("See [Doc](doc.md) or [Code](src/main.go).", () => "task123");

    const docLink = screen.getByRole("link", { name: "Doc" });
    expect(docLink).toHaveAttribute("href", "/task/@task123/view?path=doc.md");
    expect(docLink).toHaveAttribute("data-app-link");

    const codeLink = screen.getByRole("link", { name: "Code" });
    expect(codeLink).toHaveAttribute("href", "/task/@task123/view?path=src%2Fmain.go");
    expect(codeLink).toHaveAttribute("data-app-link");
    expect(codeLink).not.toHaveAttribute("target");
  });

  it("links inline Markdown images to the full-screen viewer without nesting links", () => {
    const { container } = renderMarkdown(
      '![Shot](/shots/a.png) ![](/shots/unnamed.png) ![Web](https://example.com/pic.png?a=1&amp;b=2) ![](https://example.com/unnamed.png) [![Linked](/shots/b.png)](/docs/guide.md) <a href="https://docs.example/">![HtmlLinked](/shots/c.png)</a> <picture><source media="(prefers-color-scheme: dark)" srcset="https://example.com/dark.png"><img src="https://example.com/light.png" alt="Themed"></picture> ![Data](data:image/png;base64,AA==)',
      () => "task123",
    );

    const shotLink = screen.getByRole("link", { name: "Shot" });
    expect(shotLink).toHaveAttribute("href", "/task/@task123/view?path=%2Fshots%2Fa.png&fullscreen=1");
    expect(shotLink).toHaveAttribute("data-app-link");
    expect(shotLink).not.toHaveAttribute("target");
    expect(shotLink.querySelector("img")).toHaveAttribute(
      "src",
      "/api/caic/v2/tasks/task123/raw?path=%2Fshots%2Fa.png",
    );

    const unnamedLink = screen.getByRole("link", { name: "View image full screen" });
    expect(unnamedLink).toHaveAttribute("href", "/task/@task123/view?path=%2Fshots%2Funnamed.png&fullscreen=1");
    expect(unnamedLink).toHaveAttribute("data-app-link");

    const webLink = screen.getByRole("link", { name: "Web" });
    expect(webLink).toHaveAttribute("href", "https://example.com/pic.png?a=1&b=2");
    expect(webLink.querySelector("img")).toHaveAttribute("src", "https://example.com/pic.png?a=1&b=2");
    expect(webLink).toHaveAttribute("target", "_blank");
    expect(webLink).toHaveAttribute("rel", "noopener noreferrer");
    expect(webLink).not.toHaveAttribute("data-app-link");

    const unnamedWebLink = screen.getByRole("link", { name: "Open image in new tab" });
    expect(unnamedWebLink).toHaveAttribute("href", "https://example.com/unnamed.png");
    expect(unnamedWebLink).toHaveAttribute("target", "_blank");
    expect(unnamedWebLink).toHaveAttribute("rel", "noopener noreferrer");

    const linked = screen.getByRole("link", { name: "Linked" });
    expect(linked).toHaveAttribute("href", "/task/@task123/view?path=%2Fdocs%2Fguide.md");
    expect(linked.querySelectorAll("a")).toHaveLength(0);

    const htmlLinked = screen.getByRole("link", { name: "HtmlLinked" });
    expect(htmlLinked).toHaveAttribute("href", "https://docs.example/");
    expect(htmlLinked.querySelector("img")).toHaveAttribute(
      "src",
      "/api/caic/v2/tasks/task123/raw?path=%2Fshots%2Fc.png",
    );
    expect(htmlLinked.querySelectorAll("a")).toHaveLength(0);

    const themed = screen.getByRole("link", { name: "Themed" });
    expect(themed).toHaveAttribute("href", "https://example.com/light.png");
    expect(themed).toHaveAttribute("target", "_blank");
    expect(themed.firstElementChild?.tagName).toBe("PICTURE");
    expect(screen.getByRole("img", { name: "Themed" }).parentElement?.tagName).toBe("PICTURE");

    const dataImg = screen.getByRole("img", { name: "Data" });
    expect(dataImg.closest("a")).toBeNull();
    expect(container.querySelectorAll("a a")).toHaveLength(0);
  });

  it("links inline images arriving in streamed blocks", () => {
    const [text, setText] = createSignal("Intro");
    render(() => (
      <Router>
        <Route
          path="/*"
          component={() => (
            <MarkdownTaskContext.Provider value={() => "task123"}>
              <Markdown text={text()} />
            </MarkdownTaskContext.Provider>
          )}
        />
      </Router>
    ));

    setText("Intro\n\n![Streamed](/shots/live.png)");
    const link = screen.getByRole("link", { name: "Streamed" });
    expect(link).toHaveAttribute("href", "/task/@task123/view?path=%2Fshots%2Flive.png&fullscreen=1");
    expect(link).toHaveAttribute("data-app-link");
  });

  it("keeps runtime images unlinked when MarkdownTaskContext is absent", () => {
    renderMarkdown("![Shot](/shots/a.png)");

    const img = screen.getByRole("img", { name: "Shot" });
    expect(img).toHaveAttribute("src", "/shots/a.png");
    expect(img.closest("a")).toBeNull();
  });

  it("opens external Markdown, automatic, and HTML links in new tabs", () => {
    renderMarkdown(
      '[Site](https://example.com/docs "Documentation") https://example.org <a href="//example.net">HTML</a>',
      () => "task123",
    );

    for (const name of ["Site", "https://example.org", "HTML"]) {
      const link = screen.getByRole("link", { name });
      expect(link).toHaveAttribute("target", "_blank");
      expect(link).toHaveAttribute("rel", "noopener noreferrer");
    }
    expect(screen.getByRole("link", { name: "Site" })).toHaveAttribute("title", "Documentation");
  });

  it("keeps same-origin, fragment, and email links in the current tab", () => {
    renderMarkdown(`[App](${window.location.origin}/task/123) [Section](#section) [Email](mailto:hello@example.com)`);

    for (const name of ["App", "Section", "Email"]) {
      expect(screen.getByRole("link", { name })).not.toHaveAttribute("target");
    }
  });

  it("routes in-app CAD links for STL, STEP, and 3MF models when MarkdownTaskContext is provided", async () => {
    renderMarkdown("See [Model](part.stl), [Assembly](assembly.step), or [Print](print.3mf).", () => "task123");

    const printLink = screen.getByRole("link", { name: "Print" });
    expect(printLink).toHaveAttribute("href", "/task/@task123/view?path=print.3mf");
    expect(printLink).toHaveAttribute("data-app-link");

    const stlLink = screen.getByRole("link", { name: "Model" });
    expect(stlLink).toHaveAttribute("href", "/task/@task123/view?path=part.stl");
    expect(stlLink).toHaveAttribute("data-app-link");

    const stepLink = screen.getByRole("link", { name: "Assembly" });
    expect(stepLink).toHaveAttribute("href", "/task/@task123/view?path=assembly.step");
    expect(stepLink).toHaveAttribute("data-app-link");
  });

  it("links local file destinations that contain spaces", async () => {
    const viewHref = (path: string) => `/task/@task123/view?${new URLSearchParams({ path })}`;
    renderMarkdown(
      "Fetched into [`~/src/artifacts`](file:///home/user/src/artifacts), reviewed [`Alpha`](file:///home/user/src/artifacts/Alpha Report.pdf) and [`Beta`](file:///home/user/src/artifacts/Beta Report.pdf), see [Notes](notes/My Report.md).",
      () => "task123",
    );

    expect(screen.getByRole("link", { name: "~/src/artifacts" })).toHaveAttribute(
      "href",
      viewHref("/home/user/src/artifacts"),
    );
    for (const report of ["Alpha", "Beta"]) {
      const link = screen.getByRole("link", { name: report });
      expect(link).toHaveAttribute("data-app-link");
      expect(link).toHaveAttribute("href", viewHref(`/home/user/src/artifacts/${report} Report.pdf`));
    }
    expect(screen.getByText(/, reviewed/)).toBeInTheDocument();
    expect(screen.getByText(/, see/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Notes" })).toHaveAttribute("href", viewHref("notes/My Report.md"));
  });

  it("opens a link at the line it names", async () => {
    renderMarkdown("[Fetch](file:///home/user/src/fetch.py#L1509) and [Again](/a/b.go:12)", () => "task123");

    expect(screen.getByRole("link", { name: "Fetch" })).toHaveAttribute(
      "href",
      "/task/@task123/view?path=%2Fhome%2Fuser%2Fsrc%2Ffetch.py&line=1509",
    );
    expect(screen.getByRole("link", { name: "Again" })).toHaveAttribute(
      "href",
      "/task/@task123/view?path=%2Fa%2Fb.go&line=12",
    );
  });

  it("links spaced destinations with nested labels and reference definitions", async () => {
    const viewHref = (path: string) => `/task/@task123/view?${new URLSearchParams({ path })}`;
    renderMarkdown(
      "Plan [draft v2](/docs/Plan draft.md) and [Notes][notes].\n\n[notes]: /docs/My Notes.md",
      () => "task123",
    );

    expect(screen.getByRole("link", { name: "draft v2" })).toHaveAttribute("href", viewHref("/docs/Plan draft.md"));
    expect(screen.getByRole("link", { name: "Notes" })).toHaveAttribute("href", viewHref("/docs/My Notes.md"));
  });

  it("keeps destination titles and web links intact", async () => {
    renderMarkdown('[Guide](/docs/user guide.md "User guide") [Site](https://example.com/docs)', () => "task123");

    const guide = screen.getByRole("link", { name: "Guide" });
    expect(guide).toHaveAttribute("href", "/task/@task123/view?path=%2Fdocs%2Fuser+guide.md");
    expect(guide).toHaveAttribute("title", "User guide");
    expect(screen.getByRole("link", { name: "Site" })).toHaveAttribute("href", "https://example.com/docs");
  });

  it("leaves code spans and web destinations untouched", async () => {
    renderMarkdown("`[Guide](/code span.md)` then [Web](https://example.com/a b)", () => "task123");

    expect(screen.getByText("[Guide](/code span.md)")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Guide" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Web" })).not.toBeInTheDocument();
  });

  it("rewrites resolvable conversation:// links and autolinks to in-app routes", () => {
    const resolvedCalls: Array<[string, string | null]> = [];
    renderMarkdown(
      "See [Other task](conversation://conv-task), <conversation://conv-subagent>, and [Missing](conversation://conv-missing).",
      () => "task123",
      (conversationId, taskId) => {
        resolvedCalls.push([conversationId, taskId]);
        if (conversationId === "conv-task") return "/task/@other1+fix";
        if (conversationId === "conv-subagent") return "/task/@task123/view?path=transcript.jsonl";
        return null;
      },
    );

    const taskLink = screen.getByRole("link", { name: "Other task" });
    expect(taskLink).toHaveAttribute("href", "/task/@other1+fix");
    expect(taskLink).toHaveAttribute("data-app-link");
    expect(taskLink).not.toHaveAttribute("target");

    const subagentLink = screen.getByRole("link", { name: "conversation://conv-subagent" });
    expect(subagentLink).toHaveAttribute("href", "/task/@task123/view?path=transcript.jsonl");
    expect(subagentLink).toHaveAttribute("data-app-link");

    // Unresolvable conversation:// hrefs are stripped by DOMPurify so they do not become dead protocol links.
    expect(screen.queryByRole("link", { name: "Missing" })).not.toBeInTheDocument();
    expect(screen.getByText("Missing")).toBeInTheDocument();
    expect(resolvedCalls).toEqual([
      ["conv-task", "task123"],
      ["conv-subagent", "task123"],
      ["conv-missing", "task123"],
    ]);
  });

  it("updates streaming paragraphs in place and preserves committed prefix blocks", () => {
    const [text, setText] = createSignal("Hello");
    const { container } = render(() => (
      <Router>
        <Route path="/*" component={() => <Markdown text={text()} />} />
      </Router>
    ));

    const firstParagraph = container.querySelector("p");
    expect(firstParagraph).toHaveTextContent("Hello");

    setText("Hello world");
    expect(container.querySelector("p")).toBe(firstParagraph);
    expect(firstParagraph).toHaveTextContent("Hello world");

    setText("Hello world\n\nSecond paragraph");
    const paragraphs = container.querySelectorAll("p");
    expect(paragraphs).toHaveLength(2);
    const committedFirst = paragraphs[0];
    const trailingSecond = paragraphs[1];
    expect(committedFirst).toHaveTextContent("Hello world");
    expect(trailingSecond).toHaveTextContent("Second paragraph");

    setText("Hello world\n\nSecond paragraph extended");
    expect(container.querySelectorAll("p")[0]).toBe(committedFirst);
    expect(container.querySelectorAll("p")[1]).toBe(trailingSecond);
    expect(trailingSecond).toHaveTextContent("Second paragraph extended");
  });
});
