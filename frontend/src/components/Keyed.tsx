// Keyed renders one element per key and updates it in place when the items are rebuilt.

import { createMemo, For, type JSX } from "solid-js";

// For keys by object identity, so items rebuilt by a refresh or a clock tick
// would replace every element, dropping its focus and a click in progress.
// Items that share a key render once, with the last one's value. Use Index
// instead where the position identifies the item.
export default function Keyed<T>(props: {
  each: readonly T[];
  by: (item: T) => string;
  children: (item: () => T, key: string) => JSX.Element;
}) {
  const items = createMemo(() => new Map(props.each.map((item) => [props.by(item), item])));
  return (
    <For each={[...items().keys()]}>
      {(key) => {
        if (!items().has(key)) return null;
        // A removed item keeps its last value until its element is disposed.
        return props.children(
          createMemo((last: T) => (items().has(key) ? (items().get(key) as T) : last), items().get(key) as T),
          key,
        );
      }}
    </For>
  );
}
