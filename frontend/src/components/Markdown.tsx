// Markdown safely renders prompt, agent, and file text with optional soft breaks, viewer links, copyable code, Pele diagrams, and a placeable raw toggle.

import {
  Show,
  createContext,
  createEffect,
  createSignal,
  onCleanup,
  onMount,
  useContext,
  type Accessor,
} from "solid-js";
import { Portal } from "solid-js/web";
import { useNavigate } from "@solidjs/router";
import { Marked, Renderer, Tokenizer, type Tokens } from "marked";
import DOMPurify from "dompurify";
import CopyIcon from "@material-symbols/svg-400/outlined/content_copy.svg?solid";
import CheckIcon from "@material-symbols/svg-400/outlined/check.svg?solid";

import Alert from "./Alert";
import { copyText } from "../clipboard";
import type { ErrorMessage } from "@gomodedev/gomode/web/Errors";
import { errorMessage } from "../errors";
import styles from "./Markdown.module.css";
import { MarkdownConversationContext } from "../MarkdownConversationContext";
import {
  conversationIdFromHref,
  runtimeFilePath,
  runtimeFileTarget,
  taskRawPath,
  taskRawURL,
  taskViewURL,
} from "../runtimePath";
import { withQuery } from "../taskPath";
import type { TaskViewNavigationState } from "../taskView";
import { createMermaidDiagrams, toggleMermaidView } from "../mermaid";

/** The task whose runtime files markdown paths name. Without it, links stay ordinary. */
export const MarkdownTaskContext = createContext<Accessor<string>>();

function markExternalLink(node: HTMLAnchorElement): boolean {
  if ((node.protocol !== "http:" && node.protocol !== "https:") || node.origin === window.location.origin) {
    return false;
  }
  node.setAttribute("target", "_blank");
  node.setAttribute("rel", "noopener noreferrer");
  return true;
}

const markdownSanitizer = DOMPurify();
markdownSanitizer.addHook("afterSanitizeAttributes", (node) => {
  if (node instanceof HTMLAnchorElement) markExternalLink(node);
});

// Content cannot submit authenticated forms or install page-wide CSS.
function sanitizeMarkdown(raw: string): string {
  return markdownSanitizer
    .sanitize(raw, {
      USE_PROFILES: { html: true },
      FORBID_TAGS: ["form", "style"],
      FORBID_ATTR: ["form", "formaction", "formenctype", "formmethod", "formtarget"],
    })
    .trim();
}

// Wrap standalone inline images from the parsed DOM so ancestry (including raw
// HTML anchors and <picture> elements) and entity-decoded URLs are authoritative.
function wrapInlineImages(root: ParentNode, currentTaskId: string | null) {
  for (const img of root.querySelectorAll("img")) {
    const target = img.closest("picture") ?? img;
    if (target.closest("a") !== null) continue;
    const src = img.getAttribute("src") ?? "";
    const hasAlt = (img.getAttribute("alt") ?? "").trim() !== "";
    const rawPath = currentTaskId === null ? null : taskRawPath(currentTaskId, src);
    const link = document.createElement("a");
    if (rawPath !== null && currentTaskId !== null) {
      link.setAttribute("data-app-link", "");
      link.setAttribute("href", withQuery(taskViewURL(currentTaskId, rawPath), "fullscreen", "1"));
      if (!hasAlt) link.setAttribute("aria-label", "View image full screen");
    } else {
      link.setAttribute("href", src);
      if (!markExternalLink(link)) continue;
      if (!hasAlt) link.setAttribute("aria-label", "Open image in new tab");
    }
    link.className = styles.imageLink;
    target.replaceWith(link);
    link.appendChild(target);
  }
}

function htmlToNodes(html: string, currentTaskId: string | null): ChildNode[] {
  const tpl = document.createElement("template");
  tpl.innerHTML = html;
  wrapInlineImages(tpl.content, currentTaskId);
  return [...tpl.content.childNodes];
}

function tryUpdatePlainParagraph(prevNodes: readonly ChildNode[], nextNodes: readonly ChildNode[]): boolean {
  if (prevNodes.length !== 1 || nextNodes.length !== 1) return false;
  const prev = prevNodes[0];
  const next = nextNodes[0];
  if (!prev || !next || prev.nodeName !== "P" || next.nodeName !== "P") return false;
  if (prev.childNodes.length !== 1 || next.childNodes.length !== 1) return false;
  const prevText = prev.firstChild;
  const nextText = next.firstChild;
  if (!prevText || !nextText || prevText.nodeType !== Node.TEXT_NODE || nextText.nodeType !== Node.TEXT_NODE)
    return false;
  prevText.nodeValue = nextText.nodeValue;
  return true;
}

const markdownTokenizer = {
  link(this: Tokenizer, src: string): Tokens.Link | Tokens.Image | undefined {
    const token = Tokenizer.prototype.link.call(this, src);
    if (token) return token;
    const repair = repairHeadLink(src);
    if (!repair) return undefined;
    const repaired = Tokenizer.prototype.link.call(this, repair.source);
    if (repaired) repaired.raw = repair.raw;
    return repaired;
  },
  def(this: Tokenizer, src: string): Tokens.Def | undefined {
    const token = Tokenizer.prototype.def.call(this, src);
    if (token) return token;
    const repair = repairHeadDefinition(src);
    if (!repair) return undefined;
    const repaired = Tokenizer.prototype.def.call(this, repair.source);
    if (repaired) repaired.raw = repair.raw;
    return repaired;
  },
};

const markdownRenderer = {
  code(this: Renderer, token: Tokens.Code): string {
    const code = Renderer.prototype.code.call(this, token) as string;
    if (token.codeBlockStyle === "indented") return code;
    const blockClass = token.text.includes("\n")
      ? styles.codeBlock
      : `${styles.codeBlock} ${styles.singleLineCodeBlock}`;

    if (token.lang === "mermaid") {
      // MermaidDiagrams inserts the diagram after Markdown sanitization.
      return `<div class="${styles.mermaidBlock}" data-mermaid-block><div class="${styles.mermaidToolbar}"><button type="button" class="${styles.mermaidToggleBtn}" data-mermaid-toggle aria-label="Show code" title="Show code" style="display: none;">code</button><button type="button" class="${styles.codeCopyBtn}" data-copy-code aria-label="Copy code block" title="Copy code block"><span class="${styles.copyIcon}" aria-hidden="true"></span><span class="${styles.checkIcon}" aria-hidden="true"></span></button></div><div class="${styles.mermaidDiagram}" data-mermaid-diagram role="img" aria-label="Mermaid diagram"><div class="${styles.mermaidPlaceholder}"></div></div><div class="${styles.mermaidSource}" data-mermaid-source style="display: none;"><div class="${blockClass}">${code}</div></div></div>\n`;
    }

    // The outer block also holds the error of a failed copy, below the code.
    return `<div data-code-block><div class="${blockClass}"><button type="button" class="${styles.codeCopyBtn}" data-copy-code aria-label="Copy code block" title="Copy code block"><span class="${styles.copyIcon}" aria-hidden="true"></span><span class="${styles.checkIcon}" aria-hidden="true"></span></button>${code}</div></div>\n`;
  },
};

// CommonMark ends a link destination at the first space, so agents that write
// local paths with spaces emit literal text. Percent-encode those spaces and
// retry the parse; code spans and web URLs stay untouched.
function repairHeadLink(src: string): { source: string; raw: string } | null {
  const start = linkHeadEnd(src);
  if (start === null) return null;
  const end = destinationEnd(src, start);
  if (end < 0) return null;
  const destination = src.slice(start, end);
  const encoded = encodeDestination(destination);
  if (encoded === destination) return null;
  // The repaired destination is longer; the token must consume the original text.
  return { source: src.slice(0, start) + encoded + src.slice(end), raw: src.slice(0, end + 1) };
}

/** Returns the index of the parenthesis that closes a link destination, or -1 across lines. */
function destinationEnd(text: string, open: number): number {
  let depth = 1;
  for (let i = open; i < text.length; i++) {
    const ch = text[i];
    if (ch === "\\") {
      i++;
    } else if (ch === "\n") {
      return -1;
    } else if (ch === "(") {
      depth++;
    } else if (ch === ")" && --depth === 0) {
      return i;
    }
  }
  return -1;
}

/** Returns the offset after "(" of a leading link or image label, or null. */
function linkHeadEnd(src: string): number | null {
  const offset = src.startsWith("![") ? 1 : 0;
  if (src[offset] !== "[") return null;
  let depth = 0;
  for (let i = offset; i < src.length; i++) {
    const ch = src[i];
    if (ch === "\\") {
      i++;
    } else if (ch === "\n") {
      return null;
    } else if (ch === "[") {
      depth++;
    } else if (ch === "]" && --depth === 0) {
      return src[i + 1] === "(" ? i + 2 : null;
    }
  }
  return null;
}

/** Returns a link definition with its local-file destination spaces encoded. */
function repairHeadDefinition(src: string): { source: string; raw: string } | null {
  const head = definitionHead.exec(src);
  if (!head) return null;
  const start = head[0].length;
  const lineEnd = src.indexOf("\n", start);
  const end = lineEnd < 0 ? src.length : lineEnd;
  const encoded = encodeDestination(src.slice(start, end));
  if (encoded === src.slice(start, end)) return null;
  return { source: src.slice(0, start) + encoded + src.slice(end), raw: src.slice(0, end) };
}

const definitionHead = /^ {0,3}\[[^\]\n]*\]:[ \t]*/;
const localPathPrefix = /^(?:file:\/\/\/|\/|\.{1,2}\/|~\/)/;
const quotedTitle = /^(.*?)(\s+(?:"[^"]*"|'[^']*'))$/;
const parenTitle = /^([^\s]+)(\s+\([^)]*\))$/;

function encodeDestination(destination: string): string {
  const dest = destination.trim();
  if (dest !== destination || !dest.includes(" ") || !isLocalPath(dest)) return destination;
  const titled = quotedTitle.exec(dest) ?? parenTitle.exec(dest);
  const path = titled?.[1] ?? dest;
  if (!path.includes(" ")) return destination;
  return path.replace(/ /g, "%20") + (titled?.[2] ?? "");
}

/** Accepts absolute, home, and relative paths that name a container file. */
function isLocalPath(dest: string): boolean {
  if (localPathPrefix.test(dest)) return true;
  if (/^[a-z][a-z0-9+.-]*:/i.test(dest) || dest.startsWith("//") || dest.startsWith("#")) return false;
  return dest.includes("/");
}

/**
 * baseDir is the runtime directory of the rendered document. Relative links
 * and images resolve against it; without it the task checkout owns them.
 */
// MarkdownRawToolbar switches a Markdown between rendered and raw text and
// copies the raw text. It stays visible while raw mode is active, when it has
// keyboard focus, or when a hovered ancestor is marked data-raw-scope.
export function MarkdownRawToolbar(props: { text: string; raw: boolean; onToggle: () => void }) {
  const [copied, setCopied] = createSignal(false);
  const [copyError, setCopyError] = createSignal<ErrorMessage | null>(null);
  return (
    <div class={styles.rawToolbar} data-raw-active={props.raw ? "" : undefined}>
      <Show when={props.raw && copyError()}>{(error) => <Alert error={error()} />}</Show>
      <button
        class={styles.rawToolbarBtn}
        onClick={() => {
          props.onToggle();
          setCopyError(null);
        }}
        title={props.raw ? "Show rendered" : "Show raw"}
      >
        {props.raw ? "rendered" : "raw"}
      </button>
      <Show when={props.raw}>
        <button
          class={`${styles.rawCopyBtn} ${copied() ? styles.copied : ""}`}
          onClick={() => {
            setCopyError(null);
            copyText(props.text)
              .then(() => {
                setCopied(true);
                setTimeout(() => setCopied(false), 1500);
              })
              .catch((err: unknown) => setCopyError(errorMessage(err, "copy the text")));
          }}
          title="Copy to clipboard"
        >
          <CopyIcon width={14} height={14} class={styles.copyIcon} />
          <CheckIcon width={14} height={14} class={styles.checkIcon} />
        </button>
      </Show>
    </div>
  );
}

// Markdown overlays its raw toolbar at its top right unless the caller sets raw,
// which means the caller places MarkdownRawToolbar itself, such as in a card
// header beside the time.
export default function Markdown(props: {
  text: string;
  baseDir?: string;
  breaks?: boolean;
  hideControls?: boolean;
  raw?: boolean;
}) {
  const taskId = useContext(MarkdownTaskContext);
  const resolveConversation = useContext(MarkdownConversationContext);
  const navigate = useNavigate();
  const runtimePath = (href: string) => (taskId ? runtimeFilePath(href, props.baseDir ?? null) : null);
  const runtimeTarget = (href: string) => (taskId ? runtimeFileTarget(href, props.baseDir ?? null) : null);
  const marked = new Marked({
    gfm: true,
    tokenizer: markdownTokenizer,
    renderer: {
      ...markdownRenderer,
      link(this: Renderer, token: Tokens.Link): string {
        const conversationId = conversationIdFromHref(token.href);
        if (conversationId !== null) {
          const resolved = resolveConversation?.(conversationId, taskId ? taskId() : null) ?? null;
          if (resolved === null) return Renderer.prototype.link.call(this, token) as string;
          return (
            Renderer.prototype.link.call(this, {
              ...token,
              href: resolved,
            }) as string
          ).replace("<a ", "<a data-app-link ");
        }
        const target = runtimeTarget(token.href);
        if (target === null || !taskId) return Renderer.prototype.link.call(this, token) as string;
        return (
          Renderer.prototype.link.call(this, {
            ...token,
            href: taskViewURL(taskId(), target.path, target.line),
          }) as string
        ).replace("<a ", "<a data-app-link ");
      },
      image(this: Renderer, token: Tokens.Image): string {
        const path = runtimePath(token.href);
        if (path === null || !taskId) return Renderer.prototype.image.call(this, token) as string;
        return Renderer.prototype.image.call(this, { ...token, href: taskRawURL(taskId(), path) }) as string;
      },
    },
  });
  const [localRaw, setLocalRaw] = createSignal(false);
  const raw = () => props.raw ?? localRaw();
  let wrapperRef: HTMLDivElement | undefined;
  const [markdownEl, setMarkdownEl] = createSignal<HTMLDivElement>();
  const diagrams = createMermaidDiagrams();
  onCleanup(() => diagrams.destroy());
  // The code block whose last copy failed, and why.
  const [copyFailure, setCopyFailure] = createSignal<{ block: HTMLElement; message: ErrorMessage } | null>(null);
  let renderedEl: HTMLDivElement | null = null;
  let lastConfigKey = "";
  let renderedBlocks: { key: string; nodes: ChildNode[] }[] | null = null;

  function onWrapperClick(event: MouseEvent) {
    const target = event.target;
    if (!(target instanceof Element)) return;
    const link = target.closest<HTMLAnchorElement>("a[data-app-link]");
    // Modified clicks keep the browser's open-in-new-tab behavior.
    if (link && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      const href = link.getAttribute("href") ?? "";
      if (link.classList.contains(styles.imageLink)) {
        const state: TaskViewNavigationState = { escapeBack: true };
        navigate(href, { state });
      } else {
        navigate(href);
      }
      return;
    }
    const toggleBtn = target.closest<HTMLButtonElement>("button[data-mermaid-toggle]");
    if (toggleBtn) {
      toggleMermaidView(toggleBtn);
      return;
    }
    copyCodeBlock(target);
  }

  function copyCodeBlock(target: Element) {
    const button = target.closest<HTMLButtonElement>("button[data-copy-code]");
    if (!button) return;

    const block = button.closest<HTMLElement>("[data-code-block], [data-mermaid-block]");
    const text = block?.querySelector("pre > code")?.textContent;
    const copiedClass = styles.copied;
    if (!block || text === undefined || text === null) return;

    setCopyFailure(null);
    copyText(text)
      .then(() => {
        button.classList.add(copiedClass);
        setTimeout(() => {
          button.classList.remove(copiedClass);
        }, 1500);
      })
      .catch((err: unknown) => setCopyFailure({ block, message: errorMessage(err, "copy the code") }));
  }

  function updateDocument(el: HTMLDivElement, text: string, breaks: boolean) {
    const currentTaskId = taskId ? taskId() : null;
    const configKey = `${currentTaskId ?? ""}\0${props.baseDir ?? ""}\0${breaks ? 1 : 0}`;
    const freshContainer = el !== renderedEl || configKey !== lastConfigKey;
    renderedEl = el;
    lastConfigKey = configKey;
    if (freshContainer) {
      renderedBlocks = null;
      el.innerHTML = sanitizeMarkdown(marked.parse(text, { breaks }) as string);
      wrapInlineImages(el, currentTaskId);
      return;
    }
    const lexed = marked.lexer(text, { breaks });
    if (Object.keys(lexed.links).length > 0 || lexed.some((token) => token.type === "html")) {
      renderedBlocks = null;
      el.innerHTML = sanitizeMarkdown(marked.parse(text, { breaks }) as string);
      wrapInlineImages(el, currentTaskId);
      return;
    }
    const blocks = lexed.filter((token) => token.type !== "space");
    const blockKey = (token: { type: string; raw: string }) => `${token.type}\0${token.raw.replace(/\n+$/, "")}`;
    const renderBlock = (rawBlock: string) => sanitizeMarkdown(marked.parse(rawBlock, { breaks }) as string);
    if (renderedBlocks === null) {
      const existingNodes = [...el.childNodes];
      if (blocks.length === 1 && blocks[0]) {
        const nextNodes = htmlToNodes(renderBlock(blocks[0].raw), currentTaskId);
        if (tryUpdatePlainParagraph(existingNodes, nextNodes)) {
          renderedBlocks = [{ key: blockKey(blocks[0]), nodes: existingNodes }];
          return;
        }
      }
      el.replaceChildren();
      renderedBlocks = [];
    }
    let same = 0;
    while (same < renderedBlocks.length && same < blocks.length) {
      const candidate = blocks[same];
      if (!candidate || renderedBlocks[same]?.key !== blockKey(candidate)) break;
      same++;
    }
    if (same === renderedBlocks.length - 1 && same === blocks.length - 1) {
      const prev = renderedBlocks[same];
      const nextToken = blocks[same];
      if (prev && nextToken) {
        const nextNodes = htmlToNodes(renderBlock(nextToken.raw), currentTaskId);
        if (tryUpdatePlainParagraph(prev.nodes, nextNodes)) {
          prev.key = blockKey(nextToken);
          return;
        }
        for (const node of prev.nodes) node.remove();
        for (const node of nextNodes) el.appendChild(node);
        prev.key = blockKey(nextToken);
        prev.nodes = nextNodes;
        return;
      }
    }
    for (let i = same; i < renderedBlocks.length; i++) {
      for (const node of renderedBlocks[i]?.nodes ?? []) node.remove();
    }
    renderedBlocks.length = same;
    for (let i = same; i < blocks.length; i++) {
      const token = blocks[i];
      if (!token) continue;
      const nodes = htmlToNodes(renderBlock(token.raw), currentTaskId);
      for (const node of nodes) el.appendChild(node);
      renderedBlocks.push({ key: blockKey(token), nodes });
    }
  }

  createEffect(() => {
    const el = markdownEl();
    const text = props.text;
    const breaks = props.breaks ?? false;
    if (!raw() && el) updateDocument(el, text, breaks);
    // Raw mode and text without diagrams also release the diagrams they remove.
    if (wrapperRef) void diagrams.render(wrapperRef);
  });

  onMount(() => {
    const wrapper = wrapperRef;
    if (!wrapper) return;
    wrapper.addEventListener("click", onWrapperClick);
    onCleanup(() => wrapper.removeEventListener("click", onWrapperClick));
  });

  return (
    <div
      class={`${styles.markdownWrap} ${props.hideControls ? styles.controlsHidden : ""}`}
      data-markdown-wrap
      data-raw-scope
      ref={(el) => {
        wrapperRef = el;
      }}
    >
      <Show when={props.raw === undefined}>
        <div class={styles.rawAnchor}>
          <MarkdownRawToolbar text={props.text} raw={localRaw()} onToggle={() => setLocalRaw(!localRaw())} />
        </div>
      </Show>
      <Show when={raw()} fallback={<div class={styles.markdown} ref={setMarkdownEl} />}>
        <pre class={styles.rawText}>{props.text}</pre>
      </Show>
      <Show when={copyFailure()} keyed>
        {(failure) => (
          <Portal mount={failure.block}>
            <Alert error={failure.message} />
          </Portal>
        )}
      </Show>
    </div>
  );
}
