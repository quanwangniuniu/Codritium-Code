"use client";

import { AlertTriangle, Check } from "lucide-react";
import { t } from "@/shared/i18n";
import { useLocale } from "@/shared/i18n/client";
import { cn } from "@/shared/lib/cn";
import type { ConflictChoice } from "../lib/workspace-sync";
import type { ConflictState } from "../hooks/useWorkspaceSync";

// Shown above the chat composer when the backend holds file versions the
// editor has not seen (COD-117). Nothing is lost until the user picks a
// version per file; "Compare" opens a read-only diff in the editor.
export function ConflictCard({
  conflict,
  comparePath,
  onCompare,
  onChoose,
}: {
  conflict: ConflictState;
  comparePath: string | null;
  onCompare: (path: string) => void;
  onChoose: (path: string, choice: ConflictChoice) => void;
}) {
  useLocale();
  return (
    <div
      role="alert"
      className="mx-3.5 mb-2 rounded border border-ide-warn/40 bg-ide-side px-3 py-2.5 text-[11.5px] text-ide-text"
    >
      <div className="mb-1 flex items-center gap-1.5 font-semibold text-ide-warn">
        <AlertTriangle size={13} strokeWidth={1.8} />
        {t("sync_conflict_title")}
      </div>
      <p className="mb-2 text-ide-text-dim">{t("sync_conflict_body")}</p>
      <ul className="mb-2 flex flex-col gap-1.5">
        {conflict.conflicts.map(({ path }) => {
          const choice = conflict.choices[path];
          return (
            <li key={path} className="flex flex-wrap items-center gap-1.5">
              <span className="mono min-w-0 flex-1 truncate">{path}</span>
              {choice ? (
                <span className="inline-flex items-center gap-1 text-ide-good">
                  <Check size={12} strokeWidth={2} />
                  {choice === "server" ? t("sync_use_server") : t("sync_keep_mine")}
                </span>
              ) : (
                <>
                  <button
                    type="button"
                    onClick={() => onCompare(path)}
                    aria-pressed={comparePath === path}
                    className={btn(comparePath === path)}
                  >
                    {t("sync_compare")}
                  </button>
                  <button type="button" onClick={() => onChoose(path, "server")} className={btn()}>
                    {t("sync_use_server")}
                  </button>
                  <button type="button" onClick={() => onChoose(path, "mine")} className={btn()}>
                    {t("sync_keep_mine")}
                  </button>
                </>
              )}
            </li>
          );
        })}
      </ul>
      {comparePath && <p className="mb-1 text-ide-text-dim">{t("sync_compare_hint")}</p>}
      <p className="text-ide-text-muted">
        {conflict.retryText !== null ? t("sync_conflict_resend") : t("sync_conflict_submit")}
      </p>
    </div>
  );
}

function btn(active = false): string {
  return cn(
    "rounded-[3px] border-none px-2 py-0.5 text-[11px] font-semibold cursor-pointer",
    active ? "bg-ide-accent text-white" : "bg-ide-tab text-ide-text",
  );
}
