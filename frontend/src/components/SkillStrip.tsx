// SkillStrip renders loaded skill links for a task context, archived section, or child transcript.

import { Show } from "solid-js";
import { A } from "@solidjs/router";
import SkillIcon from "@material-symbols/svg-400/outlined/menu_book.svg?solid";
import type { EventSkillLoad } from "@sdk/types.gen";

import { taskViewURL } from "../runtimePath";
import Keyed from "./Keyed";
import styles from "./SkillStrip.module.css";

export default function SkillStrip(props: { taskId: string; skills: EventSkillLoad[]; label: string }) {
  return (
    <Show when={props.skills.length > 0}>
      <nav class={styles.skills} aria-label={props.label}>
        <SkillIcon class={styles.skillsIcon} width="14" height="14" aria-hidden="true" />
        <Keyed each={props.skills} by={(skill) => JSON.stringify([skill.path ?? null, skill.skill])}>
          {(skill) => (
            <Show when={skill().path} keyed fallback={<span>{skill().skill}</span>}>
              {(path) => (
                <A class={styles.skillLink} href={taskViewURL(props.taskId, path)} title={path}>
                  {skill().skill}
                </A>
              )}
            </Show>
          )}
        </Keyed>
      </nav>
    </Show>
  );
}
