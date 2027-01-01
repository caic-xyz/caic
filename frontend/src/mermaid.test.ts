// Tests Pele diagram compatibility, security limits, accessible names, streaming replacement, and source toggling.

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";
import { expect } from "@tests/expect";

import { createMermaidDiagrams, toggleMermaidView, type MermaidDiagrams } from "./mermaid";

function blockHTML(code: string): string {
  const pre = document.createElement("pre");
  pre.append(Object.assign(document.createElement("code"), { textContent: code }));
  return `<div data-mermaid-block>
    <button type="button" data-mermaid-toggle style="display: none;">code</button>
    <div data-mermaid-diagram></div>
    <div data-mermaid-source style="display: none;">${pre.outerHTML}</div>
  </div>`;
}

function parts(container: HTMLElement) {
  const block = container.querySelector<HTMLElement>("[data-mermaid-block]");
  const diagram = container.querySelector<HTMLElement>("[data-mermaid-diagram]");
  const source = container.querySelector<HTMLElement>("[data-mermaid-source]");
  const toggle = container.querySelector<HTMLButtonElement>("[data-mermaid-toggle]");
  assert.ok(block && diagram && source && toggle);
  return { block, diagram, source, toggle };
}

describe("mermaid", () => {
  let diagrams: MermaidDiagrams;
  let container: HTMLElement;

  beforeEach(() => {
    diagrams = createMermaidDiagrams();
    container = document.createElement("div");
  });

  afterEach(() => {
    diagrams.destroy();
  });

  async function renderBlock(code: string) {
    container.innerHTML = blockHTML(code);
    await diagrams.render(container);
    return parts(container);
  }

  for (const [name, code] of [
    ["flowchart", "graph TD;\nA-->B;"],
    ["sequence", "sequenceDiagram\nAlice->>Bob: Hello"],
    ["class", "classDiagram\nAnimal <|-- Duck"],
    ["state", "stateDiagram-v2\n[*] --> Ready\nReady --> [*]"],
    ["architecture", "architecture-beta\nservice api(server)[API]\nservice db(database)[Database]\napi:R -- L:db"],
  ] as const) {
    it(`renders ${name} diagrams`, async () => {
      const { diagram, source, toggle } = await renderBlock(code);
      expect(diagram.querySelector("svg")).not.toBeNull();
      expect(diagram.style.display).toBe("");
      expect(source.style.display).toBe("none");
      expect(toggle.style.display).toBe("");
    });
  }

  it("disables links, remote images, and HTML labels", async () => {
    const { diagram } = await renderBlock(`flowchart LR
      A["<img src=x onerror=alert(1)>"] --> B
      B@{ img: "https://example.com/diagram.png", label: "Remote image" }
      click A "https://example.com/"
    `);
    expect(diagram.querySelector("svg")).not.toBeNull();
    expect(diagram.querySelector("script, style, foreignObject, a, image, img, [href], [onerror]")).toBeNull();
    expect(diagram.innerHTML).not.toContain("https://example.com");
  });

  const edges = Array.from({ length: 501 }, (_, i) => `A --> B${i}`).join("\n");
  for (const [name, code] of [
    ["an unknown diagram type", "invalid diagram syntax %%%"],
    ["incomplete syntax", "graph TD;\nIncomplete -"],
    ["incomplete front matter", "---\ntitle: [\n---\nflowchart LR\nA --> B"],
    ["an oversized source", "flowchart TD\n" + "A".repeat(50_000)],
    ["too many edges", `flowchart TD\n${edges}`],
  ] as const) {
    it(`shows the source of ${name}`, async () => {
      const { diagram, source, toggle } = await renderBlock(code);
      expect(diagram.innerHTML).toBe("");
      expect(diagram.style.display).toBe("none");
      expect(source.style.display).toBe("");
      expect(toggle.style.display).toBe("none");
    });
  }

  it("gives repeated diagrams independent accessible titles and descriptions", async () => {
    container.innerHTML = blockHTML("flowchart LR\naccTitle: Pipeline\naccDescr: Build and test\nA --> B").repeat(2);
    await diagrams.render(container);
    const ids: string[] = [];
    for (const svg of container.querySelectorAll("svg")) {
      const title = svg.querySelector("title");
      const description = svg.querySelector("desc");
      expect(title?.textContent).toBe("Pipeline");
      expect(description?.textContent).toBe("Build and test");
      expect(svg.getAttribute("aria-labelledby")).toBe(title?.id);
      expect(svg.getAttribute("aria-describedby")).toBe(description?.id);
      ids.push(title?.id ?? "", description?.id ?? "");
    }
    expect(ids).toHaveLength(4);
    expect(new Set(ids).size).toBe(4);
  });

  // No other test draws these types, so their modules are not loaded yet.
  for (const [name, code, release] of [
    [
      "replaced",
      'pie\n"Old" : 1',
      () => {
        container.replaceChildren();
        return diagrams.render(container);
      },
    ],
    ["destroyed", "journey\nsection Old\nDraw: 5: Me", () => diagrams.destroy()],
  ] as const) {
    it(`does not draw a block ${name} while its diagram type loads`, async () => {
      container.innerHTML = blockHTML(code);
      const { diagram } = parts(container);
      const pending = diagrams.render(container);
      await release();
      await pending;
      expect(diagram.innerHTML).toBe("");
    });
  }

  it("toggles between the diagram and its source", async () => {
    const { block, diagram, source, toggle } = await renderBlock("graph TD;\nNodeA-->NodeB;");
    expect(toggle.textContent).toBe("code");

    toggleMermaidView(toggle);
    expect(diagram.style.display).toBe("none");
    expect(source.style.display).toBe("");
    expect(toggle.textContent).toBe("diagram");
    expect(block.dataset.view).toBe("code");

    toggleMermaidView(toggle);
    expect(diagram.style.display).toBe("");
    expect(source.style.display).toBe("none");
    expect(toggle.textContent).toBe("code");
    expect(block.dataset.view).toBe("diagram");
  });
});
