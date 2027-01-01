// Draws Mermaid code blocks with lazy-loaded Pele: column fitting, safe insertion, and source toggling.

import DOMPurify from "dompurify";
import type * as peleApi from "pele/lazy";

type Pele = typeof peleApi;

const MAX_SOURCE_LENGTH = 50_000;

const mountOptions: peleApi.MountOptions = {
  // Turn a horizontal chart that overflows its column, whatever the column's
  // width. By default Pele turns one only below 640px, and the chart shrinks in
  // a wider column until its text is hard to read.
  directionBreakpoint: Number.POSITIVE_INFINITY,
  images: false,
  links: false,
  maxEdges: 500,
  outputLimit: 4_000_000,
  responsive: true,
  sanitize: sanitizeDiagram,
  zoom: false,
};

let pele: Pele | null = null;

// Diagram SVG bypasses Markdown's HTML-only sanitizer. Preserve SVG styling,
// but disallow embedded documents, remote resources, navigation, and CSS sheets.
function sanitizeDiagram(svg: string): Node {
  return DOMPurify.sanitize(svg, {
    USE_PROFILES: { svg: true, svgFilters: true },
    FORBID_TAGS: ["a", "foreignObject", "image", "style"],
    RETURN_DOM_FRAGMENT: true,
  });
}

/** Loads Pele and the module that draws this type of diagram. */
async function loadRenderer(code: string): Promise<Pele> {
  pele ??= await import("pele/lazy");
  await pele.load(pele.detectType(code));
  return pele;
}

interface BlockParts {
  block: HTMLElement;
  code: string;
  diagramEl: HTMLElement;
  sourceEl: HTMLElement;
  toggleBtn: HTMLButtonElement;
}

function blockParts(block: HTMLElement): BlockParts | null {
  const code = block.querySelector<HTMLElement>("pre > code")?.textContent?.trim();
  const diagramEl = block.querySelector<HTMLElement>("[data-mermaid-diagram]");
  const sourceEl = block.querySelector<HTMLElement>("[data-mermaid-source]");
  const toggleBtn = block.querySelector<HTMLButtonElement>("[data-mermaid-toggle]");
  if (!code || !diagramEl || !sourceEl || !toggleBtn) return null;
  return { block, code, diagramEl, sourceEl, toggleBtn };
}

function applyView({ block, diagramEl, sourceEl, toggleBtn }: BlockParts): void {
  const isCodeView = block.dataset.view === "code";
  diagramEl.style.display = isCodeView ? "none" : "";
  sourceEl.style.display = isCodeView ? "" : "none";
  toggleBtn.style.display = "";
  toggleBtn.textContent = isCodeView ? "diagram" : "code";
  toggleBtn.title = isCodeView ? "Show diagram" : "Show code";
  toggleBtn.setAttribute("aria-label", isCodeView ? "Show diagram" : "Show code");
}

function showSourceOnly({ diagramEl, sourceEl, toggleBtn }: BlockParts): void {
  diagramEl.replaceChildren();
  diagramEl.style.display = "none";
  sourceEl.style.display = "";
  toggleBtn.style.display = "none";
}

/** Draws the Mermaid blocks of one container and redraws each one when its column changes width. */
export interface MermaidDiagrams {
  /**
   * Draws the blocks added since the last call and releases those removed, so
   * call it after every change to the container. A block whose source is
   * incomplete or invalid shows its source. Resolves once the added blocks are
   * drawn. A diagram type that has loaded before draws before this returns, so
   * replacing a block does not flash its placeholder.
   */
  render(container: HTMLElement): Promise<void>;
  /** Stops following column widths. Call it when the container goes away. */
  destroy(): void;
}

export function createMermaidDiagrams(): MermaidDiagrams {
  // The diagram elements handled so far; null while one loads or shows its
  // source instead. Pele observes the size of a mounted element until
  // destroy(), even after the element leaves the document.
  const mounts = new Map<HTMLElement, peleApi.Mounted | null>();

  function draw(renderer: Pele, parts: BlockParts): void {
    const mounted = renderer.mount(parts.diagramEl, parts.code, mountOptions);
    if (mounted.error === undefined) {
      mounts.set(parts.diagramEl, mounted);
      applyView(parts);
      return;
    }
    mounted.destroy();
    if (!(mounted.error instanceof renderer.PeleError)) {
      console.error("Failed to render Mermaid diagram", mounted.error);
    }
    showSourceOnly(parts);
  }

  async function loadAndDraw(parts: BlockParts): Promise<void> {
    try {
      const renderer = await loadRenderer(parts.code);
      // render() or destroy() may have released the block during the load.
      if (mounts.has(parts.diagramEl)) draw(renderer, parts);
    } catch (error) {
      // Type detection rejects malformed front matter, as in a partial stream.
      if (!pele || !(error instanceof pele.PeleError)) console.error("Failed to load the Mermaid renderer", error);
      showSourceOnly(parts);
    }
  }

  return {
    async render(container) {
      for (const [diagramEl, mounted] of mounts) {
        if (container.contains(diagramEl)) continue;
        mounted?.destroy();
        mounts.delete(diagramEl);
      }
      const loading: Promise<void>[] = [];
      for (const block of container.querySelectorAll<HTMLElement>("[data-mermaid-block]")) {
        const parts = blockParts(block);
        if (!parts || mounts.has(parts.diagramEl)) continue;
        mounts.set(parts.diagramEl, null);
        // Bound input before Pele's type detection preprocesses the source.
        if (parts.code.length > MAX_SOURCE_LENGTH) showSourceOnly(parts);
        else if (pele?.supports(parts.code)) draw(pele, parts);
        else loading.push(loadAndDraw(parts));
      }
      await Promise.all(loading);
    },
    destroy() {
      for (const mounted of mounts.values()) mounted?.destroy();
      mounts.clear();
    },
  };
}

/** Toggles between the rendered diagram and the underlying source code. */
export function toggleMermaidView(toggleBtn: HTMLButtonElement): void {
  const block = toggleBtn.closest<HTMLElement>("[data-mermaid-block]");
  const parts = block && blockParts(block);
  if (!parts) return;
  parts.block.dataset.view = parts.diagramEl.style.display === "none" ? "diagram" : "code";
  applyView(parts);
}
