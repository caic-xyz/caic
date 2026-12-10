// UnifiedDiffBlock renders compact conversation patches and numbered, wrapping file review.

import { createMemo, For, Show } from "solid-js";

import { annotateDiffLines, numberDiffLines, type DiffLine } from "./diffLines";
import styles from "./UnifiedDiffBlock.module.css";

type Props = {
  compact?: boolean;
  numbered?: boolean;
  hideFileHeader?: boolean;
  lineWrap?: boolean;
} & ({ diff: string; lines?: never } | { lines: DiffLine[]; diff?: never });

export default function UnifiedDiffBlock(props: Props) {
  const lines = createMemo(() => {
    const annotated = props.lines ?? annotateDiffLines(props.diff);
    return props.hideFileHeader ? annotated.filter((line) => line.kind !== "header") : annotated;
  });
  const numbered = createMemo(() => (props.numbered ? numberDiffLines(lines()) : []));
  const gutter = createMemo(
    () =>
      `${numbered().reduce((digits, row) => Math.max(digits, String(row.newLine ?? row.oldLine ?? "").length), 3)}ch`,
  );
  return (
    <pre
      tabindex={props.numbered ? 0 : undefined}
      role={props.numbered ? "region" : undefined}
      aria-label={props.numbered ? "File patch" : undefined}
      style={{ "--line-gutter": gutter() }}
      class={`${styles.block} ${props.compact ? styles.compact : ""} ${props.lineWrap ? styles.lineWrap : ""} ${props.numbered ? styles.numbered : ""}`}
    >
      <Show when={props.numbered} fallback={<For each={lines()}>{(line) => <UnifiedDiffLine line={line} />}</For>}>
        <For each={numbered()}>
          {(located) => <UnifiedDiffLine line={located.line} number={located.newLine ?? located.oldLine} />}
        </For>
      </Show>
    </pre>
  );
}

function UnifiedDiffLine(props: { line: DiffLine; number?: number | null }) {
  return (
    <div class={`${styles.line} ${diffLineClass(props.line)}`} data-line-number={props.number ?? undefined}>
      {props.line.text}
    </div>
  );
}

function diffLineClass(line: DiffLine): string {
  switch (line.kind) {
    case "added":
      return line.whitespaceOnly ? styles.lineAddedWhitespace : styles.lineAdded;
    case "deleted":
      return line.whitespaceOnly ? styles.lineDeletedWhitespace : styles.lineDeleted;
    case "hunk":
      return styles.lineHunk;
    case "header":
      return styles.lineHeader;
    case "movedAdded":
      return line.movedVariant === 1 ? styles.lineMovedAddedAlt : styles.lineMovedAdded;
    case "movedDeleted":
      return line.movedVariant === 1 ? styles.lineMovedDeletedAlt : styles.lineMovedDeleted;
    case "context":
      return "";
  }
}
