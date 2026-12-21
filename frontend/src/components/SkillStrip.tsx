// SkillStrip renders loaded skill links for a task context, archived section, or child transcript.

import { createMemo, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import SkillIcon from "@material-symbols/svg-400/outlined/menu_book.svg?solid";
import type { EventSkillLoad } from "@sdk/types.gen";

import { taskViewURL } from "../runtimePath";
import styles from "./TaskDetail.module.css";

export default function SkillStrip(props: { taskId: string; skills: EventSkillLoad[]; label: string }) {
  const byKey = createMemo(
    () => new Map(props.skills.map((skill) => [JSON.stringify([skill.path ?? null, skill.skill]), skill])),
  );
  const keys = createMemo(() => [...byKey().keys()]);
  return (
    <Show when={keys().length > 0}>
      <nav class={styles.skills} aria-label={props.label}>
        <SkillIcon class={styles.skillsIcon} width="14" height="14" aria-hidden="true" />
        <For each={keys()}>
          {(key) => {
            const skill = () => {
              const value = byKey().get(key);
              if (!value) throw new Error("Missing skill");
              return value;
            };
            return (
              <Show when={skill().path} keyed fallback={<span>{skill().skill}</span>}>
                {(path) => (
                  <A class={styles.skillLink} href={taskViewURL(props.taskId, path)} title={path}>
                    {skill().skill}
                  </A>
                )}
              </Show>
            );
          }}
        </For>
      </nav>
    </Show>
  );
}
