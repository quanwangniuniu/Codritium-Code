"use client";

import { useCallback, useMemo, useState } from "react";
import { useParams, useSearchParams } from "next/navigation";
import { WifiOff } from "lucide-react";
import { useRequireAuth } from "@/features/auth/hooks/useRequireAuth";
import {
  ActivityBar,
  type ActivityView,
} from "@/features/workspace/components/ActivityBar";
import { useRunTests } from "../hooks/useRunTests";
import { applyFileChange } from "../lib/workspace-state";
import { TestOutputPanel } from "./TestOutputPanel";
import { AppBar } from "@/features/workspace/components/AppBar";
import { ConflictCard } from "@/features/workspace/components/ConflictCard";
import { FloatingPanel } from "@/features/workspace/components/FloatingPanel";
import { EditorAreaSplit } from "@/features/workspace/components/ide/EditorAreaSplit";
import { ReadmeBody } from "@/features/workspace/components/ReadmeTab";
import { RightPanel } from "@/features/workspace/components/RightPanel";
import { SideBar } from "@/features/workspace/components/SideBar";
import { StatusBar } from "@/features/workspace/components/StatusBar";
import { useEditorPanes } from "@/features/workspace/hooks/useEditorPanes";
import { useRevertEvents } from "@/features/workspace/hooks/useRevertEvents";
import { useElapsedSeconds } from "@/features/workspace/hooks/useElapsedSeconds";
import { usePendingPatches } from "@/features/workspace/hooks/usePendingPatches";
import { useProblemSession } from "@/features/workspace/hooks/useProblemSession";
import { useRestoredSessionToast } from "@/features/workspace/hooks/useRestoredSessionToast";
import { useSessionEvents } from "@/features/workspace/hooks/useSessionEvents";
import { useSubmitSolution } from "@/features/workspace/hooks/useSubmitSolution";
import { useWorkspaceBootstrap } from "@/features/workspace/hooks/useWorkspaceBootstrap";
import { useWorkspaceSync } from "@/features/workspace/hooks/useWorkspaceSync";
import {
  addMissingFiles,
  type SyncFile,
} from "@/features/workspace/lib/workspace-sync";
import type { PatchDrafts, PendingPatch } from "@/features/workspace/types";
import { languageForFile } from "@/shared/editor/language";
import { formatDuration } from "@/shared/format";
import { t } from "@/shared/i18n";
import { useLocale } from "@/shared/i18n/client";
import { Splitter } from "@/shared/ui/Splitter";

// The problem workspace: file tree + pending patches | split editor |
// agent chat / tutor. State lives in the hooks; this component is layout.
export function WorkspacePage() {
  useLocale();
  const params = useParams<{ id: string }>();
  const search = useSearchParams();
  const slug = params.id;
  const forceFresh = search.get("fresh") === "1";

  const me = useRequireAuth();
  const handle = me?.handle ?? null;
  const { session, setSession, readSession } = useProblemSession(handle, slug);
  const { problem, sessionId, maxQueued, loadError, retry } = useWorkspaceBootstrap(
    handle,
    slug,
    forceFresh,
    setSession,
  );
  useRestoredSessionToast(session?.restoredFromStorage, handle, slug);
  const elapsed = useElapsedSeconds(session?.startedAt);

  const [activity, setActivity] = useState<ActivityView>("files");
  const [readmeFloating, setReadmeFloating] = useState(false);
  const [sideWidth, setSideWidth] = useState(280);
  const [chatWidth, setChatWidth] = useState(380);
  const handleSideResize = useCallback((dx: number) => {
    setSideWidth((w) => Math.max(200, Math.min(560, w + dx)));
  }, []);
  const handleChatResize = useCallback((dx: number) => {
    setChatWidth((w) => Math.max(280, Math.min(640, w - dx)));
  }, []);

  const fileContents = session?.fileContents ?? {};
  const messages = session?.messages ?? [];
  const fileNames = Object.keys(fileContents);

  const panes = useEditorPanes(session, setSession);
  const patches = usePendingPatches(session, sessionId, setSession);
  const { selectFile } = panes;

  // Opens the file of a new proposal, which shows its diff.
  const handleProposal = useCallback(
    (patch: PendingPatch) => {
      if (patch.tool === "FileEdit" && patch.path) {
        selectFile(patch.path);
      }
    },
    [selectFile],
  );

  const flushReverts = useRevertEvents(sessionId, readSession, setSession);
  const tests = useRunTests(sessionId, fileContents, flushReverts);
  const testFile = problem?.suggested_test_file;
  const sync = useWorkspaceSync(session, setSession);
  const { openConflict } = sync;

  const chat = useSessionEvents({
    flushReverts,
    onTestExecuted: tests.receive,
    sessionId,
    fileContents,
    setSession,
    readSession,
    onProposal: handleProposal,
    getBaseHashes: sync.getBaseHashes,
    onConflict: useCallback(
      (conflicts) => openConflict(conflicts, true),
      [openConflict],
    ),
  });

  const onConflictCompare = (path: string) => {
    sync.toggleCompare(path);
    selectFile(path);
  };

  const previewPatch =
    patches.pending.find(
      (patch) =>
        patch.tool === "FileEdit" &&
        patch.path &&
        patch.oldContent !== undefined &&
        patch.newContent !== undefined,
    ) ?? null;

  const diffPreview = previewPatch
    ? {
        toolUseId: previewPatch.toolUseId,
        path: previewPatch.path!,
        original: previewPatch.oldContent!,
        modified: previewPatch.newContent!,
      }
    : sync.compared
      ? {
          toolUseId: `conflict:${sync.compared.path}`,
          path: sync.compared.path,
          original: sync.compared.server_content,
          modified: fileContents[sync.compared.path] ?? "",
          readOnly: true,
        }
      : null;

  // Chat cards re-render, and their +/- counts follow, whenever a draft
  // changes.
  const { pending: pendingPatches, resetPendingContent, approving } = patches;
  const editorFiles = session?.fileContents;
  const patchDrafts = useMemo<PatchDrafts>(
    () => ({
      get: (toolUseId) =>
        pendingPatches.find((p) => p.toolUseId === toolUseId)?.newContent,
      reset: resetPendingContent,
      editorContent: (path) => editorFiles?.[path],
      approving: async (toolUseId) => {
        approving(toolUseId);
        await flushReverts();
      },
    }),
    [pendingPatches, resetPendingContent, editorFiles, approving, flushReverts],
  );

  const { submit, submitting } = useSubmitSolution({
    flushReverts,
    problem,
    slug,
    handle,
    sessionId,
    fileContents,
    getBaseHashes: sync.getBaseHashes,
    onConflict: useCallback(
      (conflicts) => openConflict(conflicts, false),
      [openConflict],
    ),
    onMissingFiles: useCallback(
      (sid: string, missing: SyncFile[]) =>
        setSession((prev) => addMissingFiles(prev, sid, missing)),
      [setSession],
    ),
  });

  const submitDisabled =
    submitting ||
    chat.busy ||
    patches.pending.length > 0 ||
    sync.conflict !== null;

  if (!me) return null;

  const activeFile = panes.focusedActiveFile;

  return (
    <div className="flex h-screen flex-col">
      <AppBar
        timer={formatDuration(elapsed)}
        onRun={tests.run}
        running={tests.running}
        runDisabled={!sessionId || !fileNames.length || submitDisabled || tests.running}
        onNewTest={testFile && !(testFile in fileContents) && !submitDisabled && !tests.running ? () => {
          setSession(prev => applyFileChange(prev, testFile, ""));
          selectFile(testFile);
        } : undefined}
        onSubmit={submit}
        problemTitle={problem?.title ?? slug}
        submitting={submitting}
        submitDisabled={!problem || !sessionId || submitDisabled || tests.running}
      />
      {loadError && (
        <div role="alert" className="flex shrink-0 items-center justify-center gap-3 border-b border-ide-warn/40 bg-ide-side px-3 py-2 text-xs text-ide-text">
          <span>{t(loadError)}</span>
          <button type="button" onClick={retry} className="shrink-0 font-semibold text-ide-warn underline">
            {t("workspace_retry")}
          </button>
        </div>
      )}
      {/* Submit stays possible: the backend compares the files itself. */}
      {chat.connectionLost && (
        <div role="alert" className="flex shrink-0 items-center justify-center gap-2 border-b border-ide-warn/40 bg-ide-side px-3 py-2 text-xs text-ide-text">
          <WifiOff size={14} className="shrink-0 text-ide-warn" />
          {t("workspace_connection_lost")}
        </div>
      )}
      <div className="flex min-h-0 flex-1">
        <ActivityBar active={activity} onChange={setActivity} />
        <div className="flex min-w-0 shrink-0" style={{ width: sideWidth }}>
          <SideBar
            files={fileNames.map((n) => ({ name: n, type: "file" as const }))}
            activeFile={activeFile}
            onSelectFile={panes.selectFile}
          />
        </div>
        <Splitter onResize={handleSideResize} />
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <div className="relative flex min-h-0 min-w-0 flex-1">
            <EditorAreaSplit
              panes={panes.editorPanes}
              fileContents={fileContents}
              diffPreview={diffPreview}
              onDiffPreviewChange={patches.updatePendingContent}
              readmeMD={problem?.readme_md ?? ""}
              readmeFloating={readmeFloating}
              onToggleReadmeFloat={() => setReadmeFloating((v) => !v)}
              onActivateTab={panes.activateTab}
              onCloseTab={panes.closeTab}
              onContentChange={panes.changeContent}
              onSplitFrom={panes.splitFrom}
              onClosePane={panes.closePane}
              canSplit={panes.canSplit}
              onLayoutChanged={() => panes.restoreFocus()}
            />
          </div>
          <TestOutputPanel
            key={tests.running ? "running" : tests.latest?.seq}
            report={tests.latest?.report}
            running={tests.running}
            error={tests.error}
          />
        </div>
        <Splitter onResize={handleChatResize} />
        <div className="flex min-w-0 shrink-0" style={{ width: chatWidth }}>
          <RightPanel
            sessionId={sessionId}
            submitted={false}
            fileContents={fileContents}
            fileNames={fileNames}
            messages={messages}
            onSend={chat.send}
            // Every message sends the files: none may go out, queued ones
            // included, until the user chose between the versions.
            chatSendDisabled={sync.conflict !== null}
            chatMaxQueued={maxQueued}
            chatBackendFull={chat.waitingForRoom}
            busy={chat.busy}
            chatStop={{
              onStop: () => void chat.stop(),
              enabled: chat.canStop,
              stopping: chat.stopping,
            }}
            onApply={panes.applyToActiveTab}
            onPatchResolved={patches.resolvePatch}
            patchDrafts={patchDrafts}
            chatBanner={
              sync.conflict && (
                <ConflictCard
                  conflict={sync.conflict}
                  comparePath={sync.compared?.path ?? null}
                  onCompare={onConflictCompare}
                  onChoose={(path, choice) => {
                    if (sessionId) sync.choose(sessionId, path, choice);
                  }}
                />
              )
            }
          />
        </div>
      </div>
      <StatusBar
        me={me}
        problemSlug={slug}
        language={activeFile ? languageForFile(activeFile) : "—"}
        cursorLine={1}
        cursorCol={1}
      />
      {readmeFloating && (
        <FloatingPanel
          title="README.md"
          onClose={() => setReadmeFloating(false)}
        >
          <div className="px-7 py-6">
            <ReadmeBody readme={problem?.readme_md ?? ""} />
          </div>
        </FloatingPanel>
      )}
    </div>
  );
}
