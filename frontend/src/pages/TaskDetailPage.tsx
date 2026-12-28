// TaskDetailPage is the /task/:taskId route for the live agent output stream.

import { Show } from "solid-js";

import TaskDetail from "../components/TaskDetail";
import { useAppState } from "../AppState";
import { useTaskRoute } from "../taskView";
import { DetailPane } from "../components/Layout";

export default function TaskDetailPage() {
  const s = useAppState();
  const route = useTaskRoute();

  return (
    <Show when={route.id()} keyed>
      {(taskId) => {
        const t = () => s.taskById(taskId);
        return (
          <DetailPane>
            <TaskDetail
              taskId={taskId}
              taskState={t()?.state ?? "pending"}
              cpuThrottled={t()?.cpuThrottled === true}
              autoFocusPrompt={s.claimInitialTaskFocus(taskId)}
              startedAt={t()?.startedAt}
              title={t()?.title}
              titleManual={t()?.titleManual}
              error={t()?.error}
              initialPrompt={t()?.initialPrompt}
              inPlanMode={t()?.inPlanMode}
              currentPlan={t()?.currentPlan ?? null}
              repo={t()?.repos?.[0]?.name ?? ""}
              remoteURL={t()?.repos?.[0]?.remoteURL}
              forge={t()?.repos?.[0]?.forge}
              branch={t()?.repos?.[0]?.branch ?? ""}
              baseBranch={t()?.repos?.[0]?.baseBranch ?? "main"}
              forgeOwner={t()?.forgeOwner}
              forgeRepo={t()?.forgeRepo}
              forgePR={t()?.forgePR}
              ciStatus={t()?.ciStatus}
              ciChecks={t()?.ciChecks}
              costUSD={t()?.costUSD}
              costKnown={t()?.costKnown}
              costComplete={t()?.costComplete}
              cumulativeInputTokens={t()?.cumulativeInputTokens}
              cumulativeOutputTokens={t()?.cumulativeOutputTokens}
              cumulativeCacheCreationInputTokens={t()?.cumulativeCacheCreationInputTokens}
              cumulativeCacheReadInputTokens={t()?.cumulativeCacheReadInputTokens}
              stoppedDiskUsedBytes={t()?.stoppedDiskUsedBytes ?? -1}
              diffStat={t()?.diffStat}
              repoStates={t()?.repoStates}
              unmappedRepos={t()?.unmappedRepos}
              vncPort={t()?.runtime.vncPort ?? 0}
              sudoPassword={t()?.runtime.sudoPassword}
              supportsImages={
                s.taskIntroduced(taskId) && s.harnesses().find((h) => h.name === (t()?.harness ?? ""))?.supportsImages
              }
              supportsCompact={s.harnesses().find((h) => h.name === (t()?.harness ?? ""))?.supportsCompact}
              rateLimit={t()?.rateLimit}
              now={s.now()}
              onStop={s.handleStop}
              onPurge={s.handlePurge}
              onRevive={(id) => s.handleRevive(id, s.setTaskActionError)}
              onClearContext={s.handleClearContext}
              onFork={s.handleFork}
              onQuotaRecovery={s.handleQuotaRecovery}
              parentTaskID={t()?.parentTaskID}
              childTasks={s
                .tasks()
                .filter((candidate) => candidate.parentTaskID === taskId)
                .map((candidate) => ({ id: candidate.id, title: candidate.title }))}
              onClose={() => s.navigate("/")}
              inputDraft={s.inputDraft(taskId)}
              onInputDraft={(v) => s.setInputDraft(taskId, v)}
              inputImages={s.inputImages(taskId)}
              imageConstraints={s.imageConstraints()}
              imageGeneration={s.inputImageGeneration(taskId)}
              onAddImages={(blobs) => s.addInputImages(taskId, blobs)}
              onRemoveImage={(image) => s.removeInputImages(taskId, [image])}
              pendingInput={t()?.pendingInput}
              inputEditing={s.inputEditing(taskId)}
              onEditQueuedInput={(queued) => s.editQueuedInput(taskId, queued)}
              onSendInput={(steer) => s.sendTaskInput(taskId, steer)}
              onCancelInputConversion={() => s.cancelInputConversion(taskId)}
              actionError={s.taskActionError(taskId)}
              onActionError={(message) => s.setTaskActionError(taskId, message)}
              onSyncError={(error) => s.setTaskSyncError(taskId, error)}
              answer={s.answerControls(taskId)}
            />
          </DetailPane>
        );
      }}
    </Show>
  );
}
