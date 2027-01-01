// Capture and compose the product tour video's frames: one task from its prompt to its reviewed diff.
//
// Run through scripts/tour_video.py, which encodes the numbered PNG frames that this writes to CAIC_SCREENSHOT_DIR.
import { ok } from "node:assert/strict";
import { writeFileSync } from "node:fs";
import path from "node:path";
import type { Locator, Page } from "@playwright/test";
import { apiRoute, expect, resizeViewport, test, waitForCISettle, waitForTaskState } from "../helpers";
import { type Beat, portrait, renderTour, stillScale, type TourTheme, tourThemes, tourWindow } from "../tour";
import { visualEpoch } from "../visual-fixtures";
import { prepareVisualPage, screenshotRoot, waitForVisualReadiness } from "../visual";
import type { CreateTaskReq, FileDiffResp, Harness, TaskDiffIndexResp } from "../../sdk/caic/ts/v2/types.gen";

const prompt = "Add rate limiting to the API";

// The fake runtime reports one change set for every task; the tour shows these for its own.
const patches = [
  {
    path: "backend/internal/server/ratelimit.go",
    linesAdded: 8,
    linesDeleted: 0,
    diff: `@@ -41,2 +41,10 @@ func newLimiter(db *buckets) *limiter {
 
+func (l *limiter) allow(client string) bool {
+	left, err := l.db.Take(client, l.rate)
+	if err != nil {
+		slog.Warn("rate limit", "err", err)
+		return true
+	}
+	return left > 0
+}
 
`,
  },
  { path: "backend/internal/server/ratelimit_test.go", linesAdded: 23, linesDeleted: 0, diff: "" },
  { path: "backend/internal/server/router.go", linesAdded: 4, linesDeleted: 1, diff: "" },
];

/** What a task card shows in the tour instead of the value that every fake task shares. */
interface TourCard {
  /** Time in the current state, and time spent working. */
  seconds: number;
  workedSeconds: number;
  contextTokens: number;
  files: number;
  added: number;
  deleted: number;
}

const tourCards: Record<string, TourCard> = {
  "Speed up the test suite": {
    seconds: 260,
    workedSeconds: 260,
    contextTokens: 212_000,
    files: 5,
    added: 96,
    deleted: 41,
  },
  "Harden the OAuth callback": {
    seconds: 95,
    workedSeconds: 95,
    contextTokens: 88_000,
    files: 3,
    added: 48,
    deleted: 12,
  },
  "Draw the onboarding diagram": {
    seconds: 720,
    workedSeconds: 340,
    contextTokens: 152_000,
    files: 1,
    added: 134,
    deleted: 0,
  },
  [prompt]: { seconds: 4, workedSeconds: 75, contextTokens: 64_000, files: 3, added: 35, deleted: 1 },
};

/** Rewrites the task list as it reaches the page. The tour's task has no changes or pull request until it is done. */
async function routeTourCards(page: Page) {
  await page.addInitScript(
    ({ cards, now, prompt }) => {
      const titles = new Map<string, string>();
      const NativeEventSource = window.EventSource;
      window.EventSource = class extends NativeEventSource {
        constructor(url: string | URL, options?: EventSourceInit) {
          super(url, options);
          if (!new URL(url, location.href).pathname.endsWith("/tasks/events")) return;
          this.addEventListener("message", (event) => {
            type WireTask = Record<string, unknown> & { id: string; title?: string };
            const value = JSON.parse(event.data) as { snapshot?: WireTask[]; upsert?: WireTask; patch?: WireTask };
            const tasks = [...(value.snapshot ?? []), value.upsert, value.patch].filter((task) => task !== undefined);
            if (tasks.length === 0) return;
            for (const task of tasks) {
              if (task.title) titles.set(task.id, task.title);
              const title = titles.get(task.id) ?? "";
              const card = cards[title];
              if (!card) continue;
              const done = title !== prompt || sessionStorage.getItem("tour-done") !== null;
              if ("stateUpdatedAt" in task) task.stateUpdatedAt = now / 1000 - card.seconds;
              if ("duration" in task) task.duration = done ? card.workedSeconds : card.seconds;
              if ("contextUsed" in task) task.contextUsed = card.contextTokens;
              if (!done) {
                for (const key of ["diffStat", "repoStates", "forgePR", "forgePRState", "ciStatus", "ciChecks"])
                  delete task[key];
              } else if (Array.isArray(task.repoStates)) {
                for (const state of task.repoStates)
                  Object.assign(state, {
                    changedFiles: card.files,
                    linesAdded: card.added,
                    linesDeleted: card.deleted,
                    uncommittedFiles: 0,
                  });
              }
            }
            Object.defineProperty(event, "data", { value: JSON.stringify(value) });
          });
        }
      };
    },
    { cards: tourCards, now: visualEpoch, prompt },
  );
}

async function routeTourDiff(page: Page) {
  await page.route(apiRoute("/tasks/*/diff/index"), async (route) => {
    const response = await route.fetch();
    const index = (await response.json()) as TaskDiffIndexResp;
    const files = patches.map(({ path, linesAdded, linesDeleted }) => ({
      path,
      linesAdded,
      linesDeleted,
      oldSize: -1,
      newSize: -1,
    }));
    for (const repository of index.repositories) {
      repository.diffBase = "c73049e9a41f0b6d2e85f7a90c1d3b64e8f25a17";
      repository.files = files;
      repository.uncommitted = [];
      for (const commit of repository.commits) Object.assign(commit, { subject: "Limit API requests", stat: files });
    }
    await route.fulfill({ response, json: index });
  });
  await page.route(apiRoute("/tasks/*/diff/{file,range}?*"), async (route) => {
    const file = new URL(route.request().url()).searchParams.get("path");
    const patch = patches.find((entry) => entry.path === file);
    ok(patch, `unexpected tour diff: ${file}`);
    const header = `diff --git a/${file} b/${file}\n--- a/${file}\n+++ b/${file}\n`;
    await route.fulfill({ json: { diff: header + patch.diff } satisfies FileDiffResp });
  });
}

test.use({ viewport: tourWindow, deviceScaleFactor: stillScale });

test("generate the product tour", async ({ page, api, browser }) => {
  test.setTimeout(600_000);
  const fixtures = process.env.CAIC_E2E_FIXTURE_DIR;
  ok(fixtures);
  let step = 0;
  /** Lets the fake agent emit its next record. */
  const advance = () => writeFileSync(path.join(fixtures, `tour-${++step}`), "");
  const visual = await prepareVisualPage(page);
  if (portrait) {
    // The phone shows the app in Go Mode, with its voice bar.
    await visual.advertiseVoice({
      choices: [{ id: "realtime", label: "Realtime", transports: ["webrtc"] }],
      defaults: [{ transport: "webrtc", id: "realtime" }],
    });
  }
  await routeTourCards(page);
  await routeTourDiff(page);
  // The visual page shows the "md" runtime, which the fake server does not offer.
  await page.route(apiRoute("/tasks"), async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const request = route.request().postDataJSON() as CreateTaskReq;
    delete request.runtimeName;
    await route.continue({ postData: JSON.stringify(request) });
  });

  const repo = (await api.listRepos())?.[0];
  ok(repo);
  // Two prompts keep the fake agent running, and the last one lets it finish.
  const running = "Implement rate limiting for API endpoints";
  const finished = "Explain light refraction in water with an interactive diagram";
  const others: { text: string; title: string; harness: Harness; model: string; state: string }[] = [
    {
      text: finished,
      title: "Draw the onboarding diagram",
      harness: "pi",
      model: "deepseek/deepseek-flash",
      state: "waiting",
    },
    {
      text: running,
      title: "Speed up the test suite",
      harness: "antigravity",
      model: "gemini-4-neon",
      state: "running",
    },
    { text: running, title: "Harden the OAuth callback", harness: "codex", model: "gpt-6.3-astra", state: "running" },
  ];
  const ids: string[] = [];
  for (const other of others) {
    const { id } = await api.createTask({
      initialPrompt: { text: other.text },
      repos: [{ name: repo.path }],
      harness: other.harness,
      model: other.model,
      effort: "high",
    });
    await waitForTaskState(api, id, other.state, 30_000);
    await api.setTaskTitle(id, { title: other.title });
    ids.push(id);
  }
  await waitForCISettle(api, ids.slice(0, 1));

  const beats: Beat[] = [];
  const still = async () => {
    const shot = async (colorScheme: TourTheme) => {
      await page.emulateMedia({ colorScheme });
      await waitForVisualReadiness(page);
      // The voice bar mounts after the page, on every load.
      if (portrait) {
        await expect(page.getByRole("button", { name: "Connect voice assistant", exact: true })).toBeVisible();
      }
      return page.screenshot({ animations: "disabled", caret: "hide" });
    };
    return { dark: await shot("dark"), light: await shot("light") };
  };
  const box = async (locator: Locator) => {
    const bounds = await locator.boundingBox();
    ok(bounds, "the tour points at a hidden element");
    return bounds;
  };
  // Clicks after the cursor has travelled, on the still that precedes the click.
  const click = async (locator: Locator, beat: Omit<Beat, "still" | "cursor">) => {
    await locator.scrollIntoViewIfNeeded();
    beats.push({ ...beat, still: await still(), cursor: await box(locator), click: true });
    await locator.click();
    await page.mouse.move(0, 0);
  };

  await resizeViewport(page, tourWindow);
  await page.goto("/");
  await expect(page.locator("[data-task-id]")).toHaveCount(others.length);
  const input = page.getByTestId("prompt-input");
  const top = { x: 0, y: 40, width: 800, height: 440 };

  beats.push({ still: await still(), seconds: 1.6, caption: "Run several coding agents at once" });
  await click(input, { seconds: 1.2, focus: top, caption: "Describe a task" });
  for (let length = 2; length <= prompt.length; length += 2) {
    await input.fill(prompt.slice(0, length));
    beats.push({ still: await still(), seconds: 0.09, focus: top, caption: "Describe a task", cut: true });
  }
  await click(page.getByTestId("submit-task"), { seconds: 1.6, caption: "Describe a task" });

  await expect(page).toHaveURL(/\/task\//);
  const task = (await api.listTasks())?.find((entry) => entry.initialPrompt.text === prompt);
  ok(task);
  const transcript = page.getByTestId("task-message-area");
  // Streams a sentence as the fake agent does, two words at a time.
  const stream = async (text: string, caption: string, focus?: Beat["focus"]) => {
    const words = text.split(" ");
    for (let count = 2; count < words.length + 2; count += 2) {
      advance();
      await expect(transcript).toContainText(words.slice(0, count).join(" "));
      beats.push({ still: await still(), seconds: 0.14, focus, caption, cut: count > 2 });
    }
  };
  const starts = "It starts in its own container";
  beats.push({ still: await still(), seconds: 0.7, caption: starts });
  await stream("I'll check how the server routes API requests before choosing where to limit them.", starts);
  advance();
  await expect(transcript.getByRole("link", { name: "backend/internal/server/router.go" })).toBeVisible();
  beats.push({ still: await still(), seconds: 1.1, caption: starts, cut: true });

  advance();
  await waitForTaskState(api, task.id, "asking", 30_000);
  const choice = page.getByTestId("ask-option-SQLite");
  await expect(choice).toBeVisible();
  const ask = await box(transcript);
  beats.push({ still: await still(), seconds: 2.2, focus: ask, caption: "Answer when it needs you" });
  await click(choice, { seconds: 1.3, focus: ask, caption: "Answer when it needs you" });
  await click(page.getByTestId("ask-submit"), { seconds: 1.3, focus: ask, caption: "Answer when it needs you" });

  const works = "It writes the code and runs the tests";
  await expect(transcript.getByRole("button", { name: "Submit" })).toHaveCount(0);
  // Move the cursor off the text that follows.
  const aside = { x: ask.x + ask.width * 0.7, y: ask.y + ask.height * 0.8, width: 0, height: 0 };
  beats.push({ still: await still(), seconds: 1.1, focus: ask, cursor: aside, caption: works });
  await stream("SQLite it is. Adding the limiter, its test, and the route.", works, ask);
  for (const tools of ["Edit", "Edit ×2", "Edit ×3", "Edit ×3, Bash"]) {
    advance();
    await expect(transcript.getByText(tools, { exact: false }).filter({ visible: true }).last()).toBeVisible();
    beats.push({
      still: await still(),
      seconds: tools.endsWith("Bash") ? 1 : 0.35,
      focus: ask,
      caption: works,
      cut: true,
    });
  }
  await page.evaluate(() => sessionStorage.setItem("tour-done", ""));
  advance();
  await waitForTaskState(api, task.id, "waiting", 30_000);
  await waitForCISettle(api, [task.id]);
  // Reload the task list with the finished task's changes and pull request.
  await page.reload();
  await expect(page.getByTestId("task-detail-header").getByText("CI: passed")).toBeVisible();
  const result = page.getByText("counters stored in SQLite", { exact: false });
  await expect(result).toBeVisible();
  await result.scrollIntoViewIfNeeded();
  beats.push({ still: await still(), seconds: 2, caption: works });

  const changes = page
    .getByTestId("task-detail-header")
    .getByRole("link", { name: /changed files/ })
    .first();
  await click(changes, { seconds: 1.4, caption: "Review the changes" });
  const file = page.getByRole("button", { name: "backend/internal/server/ratelimit.go" });
  await expect(file).toBeVisible();
  await click(file, { seconds: 1.4, caption: "Review the changes" });
  await expect(page.getByText("return left > 0", { exact: false })).toBeVisible();
  beats.push({
    still: await still(),
    seconds: 3.4,
    focus: await box(page.getByRole("region", { name: /^Changes in / })),
    caption: "Review the changes",
  });

  await page.goto("/");
  await expect(page.locator("[data-task-id]")).toHaveCount(others.length + 1);
  beats.push({ still: await still(), seconds: 2.6, caption: "Your agents. Your machine." });

  await Promise.all(tourThemes.map((theme) => renderTour(browser, beats, theme, path.join(screenshotRoot, theme))));
});
