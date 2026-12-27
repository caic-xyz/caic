// Correlates canonical subagents and detached commands with the tool calls that launched them.

import type { HistoryActivity, HistoryBackgroundCommand, HistoryMetadata } from "@sdk/types.gen";
import { toolIdentity } from "./grouping";

// activitiesByTool maps a tool call's toolIdentity to the subagents it launched.
export function activitiesByTool(metadata: HistoryMetadata | undefined): Map<string, HistoryActivity[]> {
  const byTool = new Map<string, HistoryActivity[]>();
  for (const activity of metadata?.activities ?? []) {
    if (!activity.toolUseID) continue;
    const key = toolIdentity(activity.source, activity.toolUseID);
    const list = byTool.get(key);
    if (list) list.push(activity);
    else byTool.set(key, [activity]);
  }
  return byTool;
}

// commandsByTool maps a tool call's toolIdentity to the one detached command it launched.
export function commandsByTool(metadata: HistoryMetadata | undefined): Map<string, HistoryBackgroundCommand> {
  const byTool = new Map<string, HistoryBackgroundCommand>();
  for (const command of metadata?.backgroundCommands ?? []) {
    if (command.toolUseID) byTool.set(toolIdentity(command.source, command.toolUseID), command);
  }
  return byTool;
}
