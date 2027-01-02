// Tests unified file previews, safe text and image rendering, relative Markdown links, and failures.

import { afterEach, beforeEach, describe, it } from "node:test";
import { expect, vi } from "@tests/expect";
import { wireJSON } from "@tests/wire";
import { Router } from "@solidjs/router";
import { taskRoutes } from "@tests/taskRoute";
import { cleanup, render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";

import FileContentViewer from "./FileContentViewer";
import { dirListingMediaType } from "../taskFile";

function listingResponse(listing: unknown): Response {
  return new Response(wireJSON(listing), { headers: { "Content-Type": dirListingMediaType } });
}

const textHeaders = { "Content-Type": "text/plain; charset=utf-8" };

function renderViewer(path: string, line: number | null = null) {
  const query = new URLSearchParams({ path });
  if (line !== null) query.set("line", String(line));
  window.history.replaceState(null, "", `/task/@abc/view?${query}`);
  return render(() => (
    <Router>
      {taskRoutes(() => (
        <FileContentViewer taskId="abc" taskPath="/task/@abc+test" path={path} line={line} />
      ))}
    </Router>
  ));
}

describe("FileContentViewer", () => {
  const fetchMock = vi.spyOn(globalThis, "fetch");

  beforeEach(() => {
    fetchMock.mockReset();
  });

  afterEach(() => {
    cleanup();
  });

  it("requests the file and resolves links and images against its directory", async () => {
    fetchMock.mockResolvedValue(
      new Response("# Guide\n\n[Next](next.md) [Source](../src/a.go:3) ![Shot](../shots/a.png)\n", {
        headers: textHeaders,
      }),
    );
    renderViewer("/home/user/docs/guide.md");

    expect(await screen.findByRole("heading", { name: "Guide" })).toBeInTheDocument();
    expect(fetchMock.mock.calls[0]?.[0]).toBe("/api/caic/v2/tasks/abc/raw?path=%2Fhome%2Fuser%2Fdocs%2Fguide.md");
    const next = screen.getByRole("link", { name: "Next" });
    expect(next).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fdocs%2Fnext.md");
    expect(next).not.toHaveAttribute("target");
    const source = screen.getByRole("link", { name: "Source" });
    expect(source).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fsrc%2Fa.go&line=3");
    expect(source).not.toHaveAttribute("target");
    const shot = screen.getByRole("img", { name: "Shot" });
    expect(shot).toHaveAttribute("src", "/api/caic/v2/tasks/abc/raw?path=%2Fhome%2Fuser%2Fshots%2Fa.png");
    const shotLink = screen.getByRole("link", { name: "Shot" });
    expect(shotLink).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fshots%2Fa.png&fullscreen=1");
    expect(shotLink).toHaveAttribute("data-app-link");
  });

  it("navigates in the app when a markdown link is clicked", async () => {
    fetchMock.mockResolvedValue(new Response("[Next](next.md)\n", { headers: textHeaders }));
    renderViewer("/home/user/docs/guide.md");
    await userEvent.setup().click(await screen.findByRole("link", { name: "Next" }));

    expect(window.location.pathname).toBe("/task/@abc/view");
    expect(window.location.search).toBe("?path=%2Fhome%2Fuser%2Fdocs%2Fnext.md");
  });

  it("shows front matter as a labeled source block above the body", async () => {
    fetchMock.mockResolvedValue(
      new Response("---\nname: widget\ndescription: Render widgets\n---\n# Widget\n", { headers: textHeaders }),
    );
    renderViewer("/home/user/SKILL.md");

    expect(await screen.findByRole("heading", { name: "Widget" })).toBeInTheDocument();
    expect(screen.getByText("Front matter (YAML)")).toBeInTheDocument();
    expect(screen.getByText(/description: Render widgets/)).toBeInTheDocument();
    expect(screen.queryByRole("separator")).not.toBeInTheDocument();
  });

  it("reports the server's error message", async () => {
    fetchMock.mockResolvedValue(
      Response.json({ error: { code: "NOT_FOUND", message: "file not found" } }, { status: 404 }),
    );
    renderViewer("/missing.md");

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the file. It does not exist.");
  });

  it("uses sniffed image type even when the filename says Markdown", async () => {
    fetchMock.mockResolvedValue(new Response("\x89PNG", { headers: { "Content-Type": "image/png" } }));
    renderViewer("/shot.md");
    expect(await screen.findByRole("img", { name: "/shot.md" })).toHaveAttribute(
      "src",
      "/api/caic/v2/tasks/abc/raw?path=%2Fshot.md",
    );
  });

  it("renders source code and active documents as literal text, not Markdown or HTML", async () => {
    fetchMock.mockResolvedValue(
      new Response("<script>alert(1)</script>\n# Heading", { headers: { "Content-Type": "text/html" } }),
    );
    const { container } = renderViewer("/page.html");
    expect(await screen.findByText(/<script>alert/)).toBeInTheDocument();
    expect(container.querySelector("script")).toBeNull();
    expect(screen.queryByRole("heading")).not.toBeInTheDocument();
  });

  it("sanitizes active HTML and executable URLs inside a Markdown file", async () => {
    fetchMock.mockResolvedValue(
      new Response(
        '# Notes\n\n<img src=x onerror="alert(1)"><script>alert(2)</script><style>body{display:none}</style><form method="post" action="/api/caic/v2/tasks"><button formaction="/api/caic/v2/tasks/abc/purge" form="target">Submit</button></form>\n\n[Run](javascript:alert%283%29)',
        { headers: { "Content-Type": "text/html" } },
      ),
    );
    const { container } = renderViewer("/notes.md");
    expect(await screen.findByRole("heading", { name: "Notes" })).toBeInTheDocument();
    expect(
      container.querySelector("[onerror], script, style, form, [form], [formaction], a[href^='javascript:']"),
    ).toBeNull();
  });

  it("offers raw access for unsupported binaries without retaining their body", async () => {
    let cancelled = false;
    fetchMock.mockResolvedValue(
      new Response(
        new ReadableStream({
          cancel() {
            cancelled = true;
          },
        }),
        { headers: { "Content-Type": "application/octet-stream" } },
      ),
    );
    renderViewer("/report.bin");
    expect(await screen.findByText(/No preview/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "raw file" })).toHaveAttribute(
      "href",
      "/api/caic/v2/tasks/abc/raw?path=%2Freport.bin",
    );
    expect(cancelled).toBe(true);
  });

  it("reveals and marks the line a link names", async () => {
    const scrollIntoView = vi.fn();
    const original = HTMLElement.prototype.scrollIntoView;
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: scrollIntoView });
    try {
      fetchMock.mockResolvedValue(new Response("one\ntwo\nthree\n", { headers: textHeaders }));
      const { container } = renderViewer("/notes.go", 2);

      const mark = await screen.findByText("two");
      expect(mark.tagName).toBe("MARK");
      expect(container.querySelector("pre")?.textContent).toBe("one\ntwo\nthree\n");
      expect(scrollIntoView).toHaveBeenCalledTimes(1);
    } finally {
      Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: original });
    }
  });

  it("ignores a line past the end of the file", async () => {
    fetchMock.mockResolvedValue(new Response("one\ntwo\n", { headers: textHeaders }));
    const { container } = renderViewer("/notes.go", 9);

    expect(await screen.findByText(/one/)).toBeInTheDocument();
    expect(container.querySelector("mark")).toBeNull();
  });

  it("cuts a file past the size limit and says so", async () => {
    fetchMock.mockResolvedValue(new Response(`# Big\n\n${"x".repeat(1.5 * 1024 * 1024)}\n`, { headers: textHeaders }));
    renderViewer("/big.md");

    expect(await screen.findByText(/File truncated/)).toBeInTheDocument();
  });

  it("lists a directory with sizes and links its entries and parent", async () => {
    fetchMock.mockResolvedValue(
      listingResponse({
        path: "/home/user/src/artifacts",
        entries: [
          { name: "reports", isDir: true, size: 4096 },
          { name: "summary.json", isDir: false, size: 1536, modified: new Date("2026-11-03T12:00:00.000Z") },
        ],
        truncated: false,
      }),
    );
    renderViewer("/home/user/src/artifacts");

    const dir = await screen.findByRole("link", { name: "reports/" });
    expect(dir).toHaveAttribute("href", "/task/@abc/view?path=%2Fhome%2Fuser%2Fsrc%2Fartifacts%2Freports");
    expect(screen.getByRole("link", { name: "summary.json" })).toHaveAttribute(
      "href",
      "/task/@abc/view?path=%2Fhome%2Fuser%2Fsrc%2Fartifacts%2Fsummary.json",
    );
    expect(screen.getByRole("link", { name: "Parent directory" })).toHaveAttribute(
      "href",
      "/task/@abc/view?path=%2Fhome%2Fuser%2Fsrc",
    );
    expect(screen.getByText("1.5 KiB")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "summary.json" })).toHaveAttribute(
      "title",
      "summary.json, modified " + new Date("2026-11-03T12:00:00.000Z").toLocaleString(navigator.language),
    );
    expect(screen.queryByRole("link", { name: "raw file" })).not.toBeInTheDocument();
  });

  it("reports a malformed directory listing", async () => {
    fetchMock.mockResolvedValue(listingResponse({ path: "/x", entries: "nope", truncated: false }));
    renderViewer("/x");

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load the file. An unexpected error occurred.",
    );
  });

  it("treats plain JSON as an ordinary file", async () => {
    fetchMock.mockResolvedValue(Response.json({ path: "/x", entries: [], truncated: false }));
    renderViewer("/data.json");

    expect(await screen.findByText(/No preview for this file/)).toBeInTheDocument();
  });

  it("shows a Markdown file as source when the link names a line", async () => {
    fetchMock.mockResolvedValue(new Response("# Heading\n\nBody\n", { headers: textHeaders }));
    const { container } = renderViewer("/notes.md", 2);

    expect(await screen.findByText(/Source view: the link names line 2/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Heading" })).not.toBeInTheDocument();
    expect(container.querySelector("mark")?.textContent).toBe("");
  });
});
