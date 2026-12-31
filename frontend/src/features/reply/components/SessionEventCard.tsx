"use client";

import {
  CheckCircle2,
  CircleStop,
  Clipboard,
  CornerDownLeft,
  FileSearch,
  Flag,
  Hourglass,
  PlayCircle,
  TriangleAlert,
  Undo2,
  XCircle,
} from "lucide-react";
import { toolPath, type SessionStep } from "@/features/reply/lib/session-replay";
import type { TestExecuted, TurnCompleted } from "@/shared/events/types.gen";
import { t } from "@/shared/i18n";
import { useLocale } from "@/shared/i18n/client";
import {
  AI_ACCENT,
  AI_SIDE,
  CANDIDATE_ACCENT,
  CenteredChip,
  ChangeBlock,
  DANGER_ACCENT,
  DecisionPill,
  FullCard,
  iconForTool,
  MinorLine,
  NEUTRAL_ACCENT,
  SideBubble,
  TextBlock,
  WARNING_ACCENT,
} from "./CardParts";

// SessionEventCard renders one event of a candidate's own session. The payload
// types are generated from the backend's event structs, and the switch must
// name every kind: a new one without a card does not compile.
export function SessionEventCard({ step }: { step: SessionStep }) {
  useLocale();
  const { env, proposal, approval } = step;
  const path = toolPath(proposal);
  const target = proposal && [proposal.tool, path].filter(Boolean).join(" · ");

  switch (env.kind) {
    case "session_started":
      return (
        <CenteredChip
          icon={<Flag size={12} />}
          label={t("envelope_session_started")}
          accent={NEUTRAL_ACCENT}
          subtitle={env.payload.difficulty}
        />
      );
    case "session_submitted":
      return (
        <CenteredChip
          icon={<Flag size={12} />}
          label={t("envelope_session_submitted")}
          accent={NEUTRAL_ACCENT}
          subtitle={t("envelope_submitted_detail", {
            params: {
              turns: env.payload.total_turns,
              files: (env.payload.files_changed ?? []).join(", ") || "—",
            },
          })}
        />
      );
    case "turn_completed":
      return (
        <CenteredChip
          icon={<CornerDownLeft size={12} />}
          label={t("envelope_turn_completed", { params: { turn: env.payload.turn_index } })}
          accent={NEUTRAL_ACCENT}
          subtitle={turnEnd(env.payload)}
        />
      );
    case "turn_interrupted": {
      const stopped = env.payload.cause === "candidate_stop";
      return (
        <CenteredChip
          icon={stopped ? <CircleStop size={12} /> : <TriangleAlert size={12} />}
          label={t(stopped ? "envelope_turn_stopped" : "envelope_turn_failed")}
          accent={stopped ? WARNING_ACCENT : DANGER_ACCENT}
          subtitle={env.payload.detail}
        />
      );
    }
    case "plan_mode_entered":
      return (
        <CenteredChip
          icon={<Clipboard size={12} />}
          label={t("envelope_plan_in")}
          accent={NEUTRAL_ACCENT}
          subtitle={words(env.payload.trigger)}
        />
      );
    case "plan_mode_exited":
      return (
        <CenteredChip
          icon={<Clipboard size={12} />}
          label={t("envelope_plan_out")}
          accent={NEUTRAL_ACCENT}
          subtitle={t("envelope_plan_steps", { params: { count: env.payload.plan_steps_count } })}
        />
      );

    case "tool_use_proposed": {
      const { tool, auto, input_summary } = env.payload;
      const { change } = step;
      return (
        <SideBubble
          layout={AI_SIDE}
          who={t("ai_role")}
          icon={iconForTool(tool)}
          title={t(auto ? "envelope_auto_tool" : "envelope_propose_with_tool", { params: { tool } })}
          summary={change ? path : input_summary}
        >
          {change && <ChangeBlock {...change} />}
        </SideBubble>
      );
    }
    case "tool_result": {
      const { is_error, output_summary, after_content } = env.payload;
      const tool = proposal?.tool;
      const edited = tool === "FileEdit" && !is_error;
      const modified = edited && approval?.modified === true;
      return (
        <SideBubble
          layout={AI_SIDE}
          who={t("ai_role")}
          icon={is_error ? <TriangleAlert size={13} strokeWidth={2} /> : iconForTool(tool)}
          title={
            edited
              ? t(modified ? "envelope_edit_applied_modified" : "envelope_edit_applied")
              : tool
                ? t(is_error ? "envelope_tool_failed" : "envelope_tool_result_with_tool", { params: { tool } })
                : t("envelope_tool_result")
          }
          summary={env.payload.path ?? path}
          muted
        >
          {/* What the candidate made of the AI's version of the file. */}
          {modified && after_content !== undefined && (
            <ChangeBlock before={proposal?.after_content ?? ""} after={after_content} />
          )}
          {!edited && output_summary && <TextBlock>{output_summary}</TextBlock>}
        </SideBubble>
      );
    }

    case "candidate_approved":
      // The backend let a read-only tool run; the candidate was not asked.
      if (env.payload.auto) {
        return <MinorLine label={t("envelope_auto_approved")} detail={target} />;
      }
      return (
        <DecisionPill
          icon={<CheckCircle2 size={13} strokeWidth={2} />}
          label={t(env.payload.modified ? "envelope_approved_modified" : "envelope_approved")}
          accent={CANDIDATE_ACCENT}
          target={target}
          description={env.payload.candidate_comment_excerpt}
        />
      );
    case "candidate_rejected":
      return (
        <DecisionPill
          icon={<XCircle size={13} strokeWidth={2} />}
          label={t("envelope_rejected")}
          accent={DANGER_ACCENT}
          target={target}
          description={env.payload.reason_excerpt || t("envelope_no_reason")}
        />
      );
    case "candidate_pushed_back":
      return (
        <DecisionPill
          icon={<CornerDownLeft size={13} strokeWidth={2} />}
          label={t("envelope_pushed_back")}
          accent={WARNING_ACCENT}
          target={target}
          description={env.payload.pushback_excerpt}
        />
      );
    case "decision_timed_out":
      return (
        <DecisionPill
          icon={<Hourglass size={13} strokeWidth={2} />}
          label={t("envelope_timed_out")}
          accent={WARNING_ACCENT}
          target={target}
          description={t("envelope_timed_out_detail", { params: { seconds: env.payload.timeout_sec } })}
        />
      );
    case "candidate_reverted_edit":
      return (
        <DecisionPill
          icon={<Undo2 size={13} strokeWidth={2} />}
          label={t("envelope_reverted")}
          accent={WARNING_ACCENT}
          target={(env.payload.files_affected ?? []).join(", ") || target}
          description={words(env.payload.revert_method)}
        />
      );

    case "test_executed": {
      // Earlier recordings only stored pass and failure counts.
      const passed = env.payload.status === undefined
        ? env.payload.failed === 0 && env.payload.passed > 0
        : env.payload.status === "passed";
      return (
        <FullCard
          icon={<PlayCircle size={14} strokeWidth={2} color={AI_ACCENT} />}
          title={t(env.payload.trigger === "agent" ? "envelope_tests_by_ai" : "envelope_tests_by_you")}
          accent={passed ? CANDIDATE_ACCENT : DANGER_ACCENT}
          summary={env.payload.command}
          description={testCounts(env.payload)}
          snippet={testDetail(env.payload)}
        />
      );
    }
    case "self_check_artifact":
      return (
        <FullCard
          icon={<FileSearch size={14} strokeWidth={2} color={CANDIDATE_ACCENT} />}
          title={t("envelope_self_check")}
          accent={CANDIDATE_ACCENT}
          summary={env.payload.location}
          description={words(env.payload.artifact_type)}
          snippet={env.payload.excerpt}
        />
      );

    case "compact_triggered":
      return (
        <MinorLine
          label={t("envelope_compacted")}
          detail={t("envelope_compacted_detail", {
            params: {
              count: env.payload.removed_messages,
              before: env.payload.tokens_before,
              after: env.payload.tokens_after,
            },
          })}
        />
      );
    case "first_message_classified":
      return (
        <MinorLine
          label={t("envelope_classified")}
          detail={words(env.payload.classification)}
        />
      );
    case "ai_output_read":
      return (
        <MinorLine
          label={t("envelope_output_read")}
          detail={t("envelope_output_read_detail", {
            params: {
              seconds: env.payload.pause_duration_sec,
              percent: env.payload.scroll_depth_percent,
            },
          })}
        />
      );

    default:
      return <UnknownEvent env={env} />;
  }
}

// `never` makes a kind the switch forgot a compile error. At run time it is a
// kind from a backend newer than this page: shown by name, not dropped.
function UnknownEvent({ env }: { env: never }) {
  return <MinorLine label={words((env as { kind: string }).kind)} />;
}

const words = (id: string) => id.replaceAll("_", " ");

// Why a turn ended, when it was not simply finished.
function turnEnd({ reason }: TurnCompleted): string | undefined {
  switch (reason) {
    case "normal":
      return undefined;
    case "undecided":
      return t("envelope_turn_undecided");
    case "stopped":
      return t("envelope_turn_stopped");
    case "max_turns":
      return t("envelope_turn_max_turns");
    default:
      return t("envelope_turn_aborted", { params: { why: reason.replace(/^aborted:/, "") } });
  }
}

function testCounts({ passed, failed, errors = 0 }: TestExecuted): string {
  return t("envelope_test_counts", { params: { passed, failed, errors } });
}

// The cases that did not pass, then what the run printed.
function testDetail(run: TestExecuted): string | undefined {
  const cases = (run.cases ?? [])
    .filter((c) => c.status !== "passed")
    .map((c) => [`${c.status}: ${c.name}`, c.message].filter(Boolean).join("\n"));
  const parts = [
    run.timed_out ? t("envelope_tests_timed_out") : run.error_code && words(run.error_code),
    ...cases,
    run.stdout?.trim(),
    run.stderr?.trim(),
  ];
  return parts.filter(Boolean).join("\n\n") || undefined;
}
