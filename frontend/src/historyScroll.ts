// Owns conversation reading intent and pending layout corrections through live output, disclosure, and viewport changes.
import { createEffect, onCleanup, type Accessor } from "solid-js";
import { anchorAt, anchorRow } from "./anchorKeys";

interface Anchor {
  key: string | null;
  top: number | null;
  scroll: number;
  height: number;
  viewport: number;
  width: number;
}

// A pinned target stays at the top while content around it renders, until the reader moves.
type ReadingIntent =
  | { kind: "following"; anchor: Anchor | null }
  | { kind: "reading"; anchor: Anchor }
  | { kind: "pinned"; anchor: Anchor; target: HTMLElement };
interface Correction {
  disclosure: Anchor | null;
  // A replacement can span a hidden pane. Preserve both fallback reasons if
  // the keyed row disappears before the correction runs.
  replacement: boolean;
  restore: boolean;
}

export function createHistoryScroll(
  area: Accessor<HTMLElement | undefined>,
  body: Accessor<HTMLElement | undefined>,
  taskId: Accessor<string>,
  epochValue: Accessor<number>,
  content: Accessor<unknown>,
) {
  let active = true;
  let task = "";
  let epoch = -1;
  let intent: ReadingIntent = { kind: "following", anchor: null };
  let correction: Correction | null = null;
  let writtenTop: number | null = null;
  let frame: { id: number } | null = null;
  let scrollInput = false;
  let viewport: HTMLElement | undefined;

  const nearBottom = (el: HTMLElement) => el.scrollHeight - el.scrollTop - el.clientHeight < 40;

  function viewportAnchor(el: HTMLElement): Anchor {
    return {
      key: null,
      top: null,
      scroll: el.scrollTop,
      height: el.scrollHeight,
      viewport: el.clientHeight,
      width: el.clientWidth,
    };
  }

  function anchor(el: HTMLElement): Anchor {
    const position = anchorAt(el);
    return {
      key: position.key,
      top: position.top === null ? null : position.top - el.getBoundingClientRect().top,
      scroll: el.scrollTop,
      height: el.scrollHeight,
      viewport: el.clientHeight,
      width: el.clientWidth,
    };
  }

  function measureIntent(el: HTMLElement): ReadingIntent {
    return nearBottom(el) ? { kind: "following", anchor: viewportAnchor(el) } : { kind: "reading", anchor: anchor(el) };
  }

  function write(el: HTMLElement, top: number) {
    el.scrollTop = top;
    writtenTop = el.scrollTop;
  }

  function writePin(el: HTMLElement, target: HTMLElement) {
    // Keep the area's padding above the target, as at the top of the content.
    const inset = el.clientTop + (parseFloat(getComputedStyle(el).paddingTop) || 0);
    write(el, el.scrollTop + target.getBoundingClientRect().top - el.getBoundingClientRect().top - inset);
    intent = { kind: "pinned", anchor: viewportAnchor(el), target };
  }

  function cancelFrame() {
    if (frame !== null) cancelAnimationFrame(frame.id);
    frame = null;
  }

  function correctLayout(kind: "replacement" | "restore") {
    correction ??= { disclosure: null, replacement: false, restore: false };
    correction[kind] = true;
    return correction;
  }

  function schedule() {
    cancelFrame();
    const el = area();
    if (!el) return;
    if (viewport !== el) {
      viewport = el;
      correctLayout("replacement");
    }
    const id = taskId(),
      expectedEpoch = epochValue();
    const scheduled = { id: 0 };
    frame = scheduled;
    scheduled.id = requestAnimationFrame(() => {
      if (
        !active ||
        area() !== el ||
        !el.isConnected ||
        taskId() !== id ||
        epochValue() !== expectedEpoch ||
        frame !== scheduled
      )
        return;
      frame = null;
      if (el.clientHeight === 0) {
        // Out of layout. Hold a pending structural correction for the frame
        // that brings the pane back instead of letting it wait for an unrelated
        // later frame.
        correctLayout("restore");
        return;
      }
      if (intent.kind === "pinned" && !correction?.disclosure && el.contains(intent.target)) {
        writePin(el, intent.target);
        correction = null;
        return;
      }
      const saved = intent.anchor;
      const resized = saved !== null && saved.width === el.clientWidth && saved.height !== el.scrollHeight;
      const disclosure = correction?.disclosure;
      const prior =
        disclosure ?? (intent.kind === "reading" && (correction !== null || resized) ? intent.anchor : null);
      if (prior) {
        const row = anchorRow(el, prior.key);
        // A reader at the beginning should also see newly inserted feedback.
        // Explicit disclosure anchors still preserve the clicked row.
        if (prior.scroll === 0 && !disclosure) write(el, 0);
        else if (row && prior.top !== null)
          write(el, el.scrollTop + row.getBoundingClientRect().top - el.getBoundingClientRect().top - prior.top);
        // Without a row, the height delta stands in for the hidden content only
        // while the pane width is unchanged: a reflow folds line wrapping into
        // that delta, and the browser's own scroll anchoring places the text
        // better than the correction does.
        else if (correction?.replacement && prior.width === el.clientWidth)
          write(el, prior.scroll + el.scrollHeight - prior.height);
        else if (correction?.restore && el.scrollTop === 0) write(el, prior.scroll);
      } else if (intent.kind === "following") {
        write(el, el.scrollHeight);
      }
      intent = measureIntent(el);
      scrollInput = false;
      correction = null;
    });
  }

  createEffect(() => {
    const id = taskId();
    const nextEpoch = epochValue();
    content();
    if (task !== id) {
      task = id;
      scrollInput = false;
      intent = { kind: "following", anchor: null };
      correction = null;
      writtenTop = null;
    } else if (epoch !== nextEpoch) {
      correctLayout("replacement").disclosure = null;
    }
    epoch = nextEpoch;
    schedule();
  });

  createEffect(() => {
    const el = area();
    if (!el) return;
    const observer = new ResizeObserver(schedule);
    observer.observe(el);
    const container = body();
    if (container) observer.observe(container);
    // Scroll events also come from native anchoring and layout clamping. Only
    // input may override a pending layout correction or initial tail placement.
    const input = () => {
      scrollInput = true;
      if (intent.kind === "pinned") intent = { kind: "reading", anchor: anchor(el) };
    };
    const keyInput = (event: KeyboardEvent) => {
      if (event.target !== el && event.target !== container?.parentElement) return;
      if (
        event.key === "End" &&
        event.ctrlKey &&
        !event.shiftKey &&
        !event.altKey &&
        !event.metaKey &&
        !event.defaultPrevented
      ) {
        // Native keyboard scrolling may aim at an old bottom while live output grows.
        event.preventDefault();
        correction = null;
        scrollInput = false;
        intent = { kind: "following", anchor: null };
        write(el, el.scrollHeight);
        schedule();
      } else if (["ArrowDown", "ArrowUp", "End", "Home", "PageDown", "PageUp", " "].includes(event.key)) {
        input();
      }
    };
    const pointerInput = (event: PointerEvent) => {
      const left = el.getBoundingClientRect().left + el.clientLeft;
      if (event.target === el && (event.clientX < left || event.clientX >= left + el.clientWidth)) input();
    };
    el.addEventListener("scroll", scroll);
    el.addEventListener("wheel", input, { passive: true });
    el.addEventListener("touchmove", input, { passive: true });
    el.addEventListener("pointerdown", pointerInput, { passive: true });
    el.addEventListener("keydown", keyInput);
    onCleanup(() => {
      observer.disconnect();
      el.removeEventListener("scroll", scroll);
      el.removeEventListener("wheel", input);
      el.removeEventListener("touchmove", input);
      el.removeEventListener("pointerdown", pointerInput);
      el.removeEventListener("keydown", keyInput);
    });
  });

  onCleanup(() => {
    active = false;
    cancelFrame();
    intent = { kind: "following", anchor: null };
    correction = null;
  });

  // An explicit reveal becomes the new reading position before resize and live-output corrections run.
  function reveal(target: HTMLElement) {
    const el = area();
    if (!el?.clientHeight || !el.contains(target)) return;
    const viewTop = el.getBoundingClientRect().top + el.clientTop;
    const box = target.getBoundingClientRect();
    const start = box.top - viewTop;
    const end = box.bottom - viewTop - el.clientHeight;
    const delta = start < 0 || box.height >= el.clientHeight ? start : Math.max(0, end);
    cancelFrame();
    correction = null;
    scrollInput = false;
    if (delta !== 0) write(el, el.scrollTop + delta);
    intent = { kind: "reading", anchor: anchor(el) };
  }

  return {
    reveal,
    // pin puts a target at the top, as following a link to it does, once the area is in layout.
    pin(target: HTMLElement) {
      const el = area();
      if (!el?.contains(target)) return;
      correction = null;
      scrollInput = false;
      intent = { kind: "pinned", anchor: viewportAnchor(el), target };
      schedule();
    },
    // openToolCall handles a click that opens a tool call's disclosure and keeps the opened call in view.
    openToolCall(event: MouseEvent) {
      if (event.defaultPrevented || !(event.target instanceof Element)) return;
      // A link in the row navigates instead of opening it.
      if (event.target.closest("a")) return;
      const call = event.target.closest("summary")?.parentElement;
      if (!(call instanceof window.HTMLDetailsElement) || !call.hasAttribute("data-tool-key") || call.open) return;
      // Apply the native disclosure before measuring its expanded bounds.
      event.preventDefault();
      call.open = true;
      reveal(call);
    },
    restoreAnchor(key: string, top: number | undefined) {
      const el = area();
      if (!el || top === undefined) return;
      correction = {
        replacement: correction?.replacement ?? false,
        restore: correction?.restore ?? false,
        disclosure: {
          key,
          top: top - el.getBoundingClientRect().top,
          scroll: el.scrollTop,
          height: el.scrollHeight,
          viewport: el.clientHeight,
          width: el.clientWidth,
        },
      };
      schedule();
    },
  };

  function scroll() {
    const el = area();
    if (!el || el.clientHeight === 0) return;
    const saved = intent.anchor;
    if (
      !scrollInput &&
      (!saved || saved.height !== el.scrollHeight || saved.viewport !== el.clientHeight || correction !== null)
    ) {
      schedule();
      return;
    }
    const fromInput = scrollInput;
    scrollInput = false;
    if (!fromInput && writtenTop !== null && Math.abs(el.scrollTop - writtenTop) < 1) {
      writtenTop = null;
      if (intent.kind === "reading") intent = { kind: "reading", anchor: anchor(el) };
      else intent = { ...intent, anchor: viewportAnchor(el) };
      return;
    }
    writtenTop = null;
    cancelFrame();
    correction = null;
    intent = measureIntent(el);
  }
}
