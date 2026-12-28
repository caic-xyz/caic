// Exercises the generated SDK across concurrent task creation, sync, input, restart, and purge.
import { ok } from "node:assert/strict";
import { test, expect, createTaskAPI, waitForTaskState, recentHistoryPage } from "../helpers";

test("SDK task lifecycle keeps concurrent tasks isolated", async ({ api, uniquePrompt }) => {
  const prompt = uniquePrompt("SDK lifecycle A");
  const [id, otherID] = await Promise.all([
    createTaskAPI(api, prompt),
    createTaskAPI(api, uniquePrompt("SDK lifecycle B")),
  ]);
  const [initial, other] = await Promise.all([
    waitForTaskState(api, id, "waiting"),
    waitForTaskState(api, otherID, "waiting"),
  ]);
  const repo = initial.repos?.[0];
  ok(repo);
  expect(initial.harness).toBe("claude");
  expect(initial.numTurns).toBe(1);
  expect(repo.branch).not.toBe(other.repos?.[0]?.branch);

  await test.step("list and sync preserve task and branch identity", async () => {
    expect(await api.listTasks()).toContainEqual(expect.objectContaining({ id, initialPrompt: { text: prompt } }));
    // The fake agent commits nothing, so the default-branch sync republishes the
    // tip main already holds and reports empty. The task branch is new to the
    // remote, so that sync reports synced. Both carry the same task report.
    for (const [target, branch, status] of [
      ["default", "main", "empty"],
      ["branch", repo.branch, "synced"],
    ] as const) {
      const result = await api.syncTask(id, { target });
      expect(result.status).toBe(status);
      expect(result.diffStat?.map((file) => file.path)).toEqual(["cmd/caic/main.go", "frontend/src/App.tsx"]);
      expect(result.branch).toBe(branch);
      expect(result.safetyIssues ?? []).toEqual([]);
    }
  });

  await test.step("input continues the session and restart starts a fresh turn", async () => {
    await api.sendInput(id, { prompt: { text: "tell me another" } });
    const continued = await waitForTaskState(api, id, "waiting");
    expect(continued.numTurns).toBeGreaterThan(initial.numTurns);

    await api.restartTask(id, { prompt: { text: "start over" } });
    const restarted = await waitForTaskState(api, id, "waiting");
    const manifest = await api.getHistoryManifest(id);
    const bootstrap = manifest.bootstrap;
    const recent = recentHistoryPage(manifest);
    const events = await api.getHistorySlice(
      id,
      bootstrap.scope,
      bootstrap.projectionVersion,
      bootstrap.generation,
      String(recent.first),
      recent.firstIndex,
      String(recent.last),
      recent.lastIndex,
    );
    // Reaching waiting alone could pass without a restart. The first joke
    // proves that the agent's session-local turn counter started over.
    const result = (events ?? []).filter((event) => event.message.kind === "result").at(-1);
    expect(result?.message.result?.result).toContain("Why do programmers prefer dark mode?");
    expect(restarted.repos?.[0]?.branch).toBe(repo.branch);
    expect(await api.getTask(otherID)).toMatchObject({
      state: "waiting",
      numTurns: other.numTurns,
      repos: other.repos,
    });
  });

  await test.step("purge both tasks", async () => {
    await Promise.all([api.purgeTask(id), api.purgeTask(otherID)]);
    await Promise.all([waitForTaskState(api, id, "purged"), waitForTaskState(api, otherID, "purged")]);
  });
});
