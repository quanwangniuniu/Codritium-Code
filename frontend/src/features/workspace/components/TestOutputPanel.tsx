import { t } from "@/shared/i18n";
import type { TestReport } from "../lib/test-results";

const colors = {
  passed: "text-ide-good",
  failed: "text-ide-bad",
  error: "text-ide-bad",
  skipped: "text-ide-text-dim",
};

function diagnostic(code?: string) {
  switch (code) {
    case "collection_error": return t("tests_collection");
    case "no_tests_collected": return t("tests_empty");
    case "no_tests_run": return t("tests_skipped_all");
    case "sandbox_error": return t("tests_unavailable");
    case "timeout": return t("tests_timeout");
    case "execution_error": return t("tests_execution_error");
    default: return "";
  }
}

export function TestOutputPanel({ report, running, error }: {
  report?: TestReport;
  running: boolean;
  error: string;
}) {
  if (!report && !running && !error) return null;
  const message = diagnostic(report?.error_code);
  const hideSummary = report?.error_code === "collection_error" && report.cases.length === 0;
  return (
    <details open className="max-h-[40vh] shrink-0 overflow-auto border-t border-ide-border bg-ide-editor text-xs text-ide-text">
      <summary className="sticky top-0 cursor-pointer bg-ide-side px-3 py-2 font-semibold text-ide-text-strong">
        {t("tests_title")}
        <span className="ml-3" role="status">
          {running ? t("tests_running") : error ? t("tests_error") : report && (
            <>
              <span className={colors[report.status]}>{t(`tests_${report.status}`)}</span>
              <span className="ml-3 font-normal text-ide-text-dim">
                {report.trigger === "agent" ? t("tests_agent") : t("tests_candidate")} · {report.duration_ms} ms
              </span>
            </>
          )}
        </span>
      </summary>
      {!running && (error ? <p role="alert" className="p-3 text-ide-bad">{error}</p> : report && (
        <div className="space-y-2 px-3 py-2">
          {!hideSummary && (
            <p>{report.passed} {t("tests_passed")} · {report.failed} {t("tests_failed")} · {report.errors} {t("tests_errors")}</p>
          )}
          {message && <p className="text-ide-bad">{message}</p>}
          {report.cases.map((item, i) => (
            <div key={i} className="mono break-all">
              <span className={colors[item.status]}>{t(`tests_${item.status}`)}</span> {item.name}
              {item.message && <pre className="whitespace-pre-wrap">{item.message}</pre>}
            </div>
          ))}
          {(["stdout", "stderr"] as const).map(channel => (
            <div key={channel}>
              <h4 className="border-t border-ide-border pt-2 font-semibold text-ide-text-strong">{t(`tests_${channel}`)}</h4>
              <pre className="mono whitespace-pre-wrap break-words py-1">{report[channel] || "—"}</pre>
            </div>
          ))}
        </div>
      ))}
    </details>
  );
}
