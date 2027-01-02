"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  FileSearch,
  Pencil,
  Save,
  Search,
  Terminal,
  X,
} from "lucide-react";
import { workspaceApi, type DecisionKind } from "@/features/workspace/api";
import {
  approveDecision,
  patchStats,
} from "@/features/workspace/lib/workspace-state";
import { contentHash } from "@/shared/lib/content-hash";
import { toast } from "@/shared/lib/toast";
import { cn } from "@/shared/lib/cn";
import { t } from "@/shared/i18n";
import { useLocale } from "@/shared/i18n/client";
import type { PatchDrafts, PendingPatch, ResolveCallback } from "../types";

export function PatchPreview({
  pending,
  onResolved,
  drafts,
}: {
  pending: PendingPatch;
  onResolved: ResolveCallback;
  drafts?: PatchDrafts;
}) {
  useLocale();
  const [expanded, setExpanded] = useState(false);
  const [modifying, setModifying] = useState(false);
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const editorDiffers = useEditorDiffers(pending, drafts);

  // Same draft the editor previews and Approve sends.
  const draft = drafts?.get(pending.toolUseId);
  const stats = useMemo(() => patchStats(pending, draft), [pending, draft]);

  const submit = async (
    kind: DecisionKind,
    opts: { modifiedInput?: string; reason?: string },
  ) => {
    if (busy) return;
    setBusy(true);
    if (kind !== "reject") await drafts?.approving(pending.toolUseId);
    try {
      await workspaceApi.decision(
        pending.sessionId,
        pending.toolUseId,
        kind,
        opts,
      );
      onResolved(pending.toolUseId, kind);
    } catch (e) {
      console.error("decision failed:", e);
      toast.error(t("patch_decision_failed"));
    } finally {
      setBusy(false);
    }
  };

  const currentContent = () =>
    drafts?.get(pending.toolUseId) ?? pending.newContent ?? "";

  // The diff's right side is editable, so Approve sends what is shown:
  // an edited draft goes as a modify, an untouched one as a plain approve.
  const onApprove = () => {
    const decision = approveDecision(pending, currentContent());
    submit(
      decision.kind,
      decision.kind === "modify" ? { modifiedInput: decision.modifiedInput } : {},
    );
  };

  const onReject = () => submit("reject", { reason: reason.trim() });

  const onSaveModify = () => {
    const modified = JSON.stringify({
      path: pending.path,
      content: currentContent(),
    });
    submit("modify", { modifiedInput: modified });
  };

  const onCancelModify = () => {
    drafts?.reset(pending.toolUseId);
    setModifying(false);
  };

  return (
    <div className="mb-2 overflow-hidden rounded border border-ide-border bg-ide-side">
      <button
        type="button"
        onClick={() => setExpanded((current) => !current)}
        className="flex w-full items-center gap-2 px-2.5 py-2 text-left text-[11px] text-ide-text-dim"
        aria-expanded={expanded}
      >
        <ToolIcon tool={pending.tool} />

        <span className="font-semibold text-ide-text-strong">
          {pending.tool}
        </span>

        {pending.path && (
          <span className="mono min-w-0 flex-1 truncate">{pending.path}</span>
        )}

        {!pending.path && <span className="flex-1" />}

        <span className="text-[10px] text-ide-warn">Pending</span>

        {pending.tool === "FileEdit" && (
          <span className="text-[10px]">
            <span className="text-ide-good">+{stats.added}</span>{" "}
            <span className="text-ide-bad">-{stats.removed}</span>
          </span>
        )}

        {expanded ? (
          <ChevronDown size={13} strokeWidth={1.7} />
        ) : (
          <ChevronRight size={13} strokeWidth={1.7} />
        )}
      </button>

      {expanded && <ToolBody pending={pending} />}

      {editorDiffers && (
        <div
          role="alert"
          className="flex items-start gap-1.5 border-t border-ide-border px-2.5 py-2 text-[11px] text-ide-warn"
        >
          <AlertTriangle size={12} strokeWidth={1.7} className="mt-px shrink-0" />
          <span>{t("patch_editor_differs")}</span>
        </div>
      )}

      {modifying ? (
        <ModifyActionBar
          busy={busy}
          onSave={onSaveModify}
          onCancel={onCancelModify}
        />
      ) : (
        <ActionBar
          busy={busy}
          canModify={pending.tool === "FileEdit"}
          onApprove={onApprove}
          onModify={() => setModifying(true)}
          onReject={onReject}
          reason={reason}
          setReason={setReason}
        />
      )}
    </div>
  );
}

// True when the editor's copy of the file is not the version the AI edited
// (manual edits made during this turn). Approving would replace them with
// the content shown in the diff, so the card says so.
function useEditorDiffers(
  pending: PendingPatch,
  drafts: PatchDrafts | undefined,
): boolean {
  const [differs, setDiffers] = useState(false);
  const { path, beforeHash } = pending;
  const editor =
    path && beforeHash !== undefined ? drafts?.editorContent(path) : undefined;
  const tracked = path !== undefined && beforeHash !== undefined && !!drafts;

  useEffect(() => {
    if (!tracked) return;
    let cancelled = false;
    if (editor === undefined) {
      // New file on the backend ("" hash) and none in the editor: same.
      setDiffers(beforeHash !== "");
      return;
    }
    if (beforeHash === "") {
      setDiffers(true);
      return;
    }
    contentHash(editor).then((hash) => {
      if (!cancelled) setDiffers(hash !== beforeHash);
    });
    return () => {
      cancelled = true;
    };
  }, [tracked, editor, beforeHash]);

  return tracked && differs;
}

function ToolIcon({ tool }: { tool: string }) {
  switch (tool) {
    case "Grep":
      return (
        <Search size={12} strokeWidth={1.7} className="text-ide-text-dim" />
      );
    case "Glob":
      return (
        <FileSearch size={12} strokeWidth={1.7} className="text-ide-text-dim" />
      );
    case "RunCommand":
      return <Terminal size={12} strokeWidth={1.7} className="text-ide-warn" />;
    default:
      return null;
  }
}

function ToolBody({ pending }: { pending: PendingPatch }) {
  switch (pending.tool) {
    case "FileEdit":
      return (
        <div className="border-t border-ide-border bg-ide-editor px-3 py-2.5 text-xs text-ide-text-dim">
          {pending.inputSummary}
        </div>
      );
    case "Grep":
    case "Glob":
      return (
        <div
          style={{
            padding: "10px 12px",
            fontSize: 12,
            color: "var(--text)",
            fontFamily: "ui-monospace, SF Mono, Menlo, monospace",
            background: "var(--bg-editor)",
          }}
        >
          {pending.inputSummary}
        </div>
      );
    case "RunCommand":
      return (
        <div
          style={{
            padding: "10px 12px",
            fontSize: 12,
            color: "var(--text)",
            background: "rgba(244, 162, 89, 0.07)",
            borderBottom: "1px solid rgba(244, 162, 89, 0.20)",
          }}
        >
          <div
            style={{
              display: "flex",
              alignItems: "center",
              gap: 6,
              marginBottom: 6,
              fontSize: 10,
              color: "var(--warn)",
            }}
          >
            <AlertTriangle size={11} strokeWidth={1.7} />
            <span className="uppercase tracking-[0.06em]">
              {t("patch_runcommand_warn")}
            </span>
          </div>
          <code
            className="mono"
            style={{
              display: "block",
              padding: "6px 8px",
              background: "var(--bg-editor)",
              borderRadius: 3,
              fontSize: 11.5,
              color: "var(--text-strong)",
              wordBreak: "break-all",
            }}
          >
            {pending.inputSummary}
          </code>
        </div>
      );
    default:
      return (
        <div className="px-3 py-2.5 text-xs text-ide-text">
          {pending.inputSummary}
        </div>
      );
  }
}

function ActionBar({
  busy,
  canModify,
  onApprove,
  onModify,
  onReject,
  reason,
  setReason,
}: {
  busy: boolean;
  canModify: boolean;
  onApprove: () => void;
  onModify: () => void;
  onReject: () => void;
  reason: string;
  setReason: (s: string) => void;
}) {
  const [rejectArmed, setRejectArmed] = useState(false);
  const reasonRef = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    if (rejectArmed) reasonRef.current?.focus();
  }, [rejectArmed]);

  const handleRejectClick = () => {
    if (!rejectArmed) {
      setRejectArmed(true);
      return;
    }
    onReject();
  };

  const handleCancelReject = () => {
    setRejectArmed(false);
    setReason("");
  };

  return (
    <div className="border-t border-ide-border">
      <div className="flex flex-wrap items-center gap-1.5 px-2.5 py-2">
        <button
          onClick={onApprove}
          disabled={busy || rejectArmed}
          className={btnClass("primary", busy || rejectArmed)}
        >
          <Check size={12} strokeWidth={2} /> {t("patch_approve")}
        </button>
        {canModify && (
          <button
            onClick={onModify}
            disabled={busy || rejectArmed}
            className={btnClass("secondary", busy || rejectArmed)}
          >
            <Pencil size={12} strokeWidth={1.7} /> {t("patch_modify")}
          </button>
        )}
        <span className="ml-auto inline-flex gap-1.5">
          {rejectArmed && (
            <button
              onClick={handleCancelReject}
              disabled={busy}
              className={btnClass("ghost")}
            >
              {t("cancel")}
            </button>
          )}
          <button
            onClick={handleRejectClick}
            disabled={busy}
            className={btnClass("danger")}
          >
            <X size={12} strokeWidth={1.7} />{" "}
            {rejectArmed ? t("patch_reject_confirm") : t("patch_reject")}
          </button>
        </span>
      </div>
      {rejectArmed && (
        <div className="px-2.5 pb-2.5">
          <textarea
            ref={reasonRef}
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            placeholder={t("patch_reject_reason_placeholder")}
            rows={2}
            style={{
              width: "100%",
              background: "var(--bg-editor)",
              border: "1px solid var(--border)",
              color: "var(--text)",
              padding: "5px 7px",
              borderRadius: 3,
              fontSize: 11,
              resize: "vertical",
            }}
          />
        </div>
      )}
    </div>
  );
}

type BtnTone = "primary" | "secondary" | "ghost" | "danger";

function ModifyActionBar({
  busy,
  onSave,
  onCancel,
}: {
  busy: boolean;
  onSave: () => void;
  onCancel: () => void;
}) {
  return (
    <div className="flex gap-1.5 border-t border-ide-border px-2.5 py-2">
      <button onClick={onSave} disabled={busy} className={btnClass("primary")}>
        <Save size={12} strokeWidth={2} />
        {t("patch_save_approve")}
      </button>

      <button
        onClick={onCancel}
        disabled={busy}
        className={btnClass("secondary")}
      >
        {t("cancel")}
      </button>
    </div>
  );
}

const BTN_TONE: Record<BtnTone, string> = {
  primary: "bg-ide-accent text-white",
  secondary: "bg-ide-tab text-ide-text",
  ghost: "bg-transparent text-ide-text-muted",
  danger: "bg-ide-tab text-ide-bad",
};

function btnClass(tone: BtnTone, dimmed = false): string {
  return cn(
    "inline-flex items-center gap-1 rounded-[3px] border-none px-[9px] py-1 text-[11px] font-semibold",
    BTN_TONE[tone],
    dimmed ? "cursor-default opacity-40" : "cursor-pointer",
  );
}
