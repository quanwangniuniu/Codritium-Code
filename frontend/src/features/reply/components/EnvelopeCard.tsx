"use client";

import {
  Wrench,
  CheckCircle2,
  XCircle,
  CornerDownLeft,
  PlayCircle,
  FileSearch,
  Clipboard,
  Flag,
  Undo2,
} from "lucide-react";
import type { ReplyEnvelope } from "@/features/reply/types";
import { t } from "@/shared/i18n";
import { useLocale } from "@/shared/i18n/client";
import {
  AI_ACCENT,
  AI_SIDE,
  CANDIDATE_ACCENT,
  CANDIDATE_SIDE,
  CenteredChip,
  DANGER_ACCENT,
  DecisionPill,
  FullCard,
  iconForTool,
  MinorLine,
  NEUTRAL_ACCENT,
  SideBubble,
  WARNING_ACCENT,
} from "./CardParts";

// EnvelopeCard renders one step of an official walkthrough, whose payloads are
// written for reading (description, tool_name, summary, decision_reason). The
// steps of a candidate's own session have their own card, SessionEventCard.

function pickKindPayload(env: ReplyEnvelope): {
  description: string;
  tool_name?: string;
  summary?: string;
  decision_reason?: string;
  code_snippet?: string;
} {
  const p = env.payload as Record<string, unknown>;
  return {
    description: typeof p.description === "string" ? p.description : "",
    tool_name: typeof p.tool_name === "string" ? p.tool_name : undefined,
    summary: typeof p.summary === "string" ? p.summary : undefined,
    decision_reason: typeof p.decision_reason === "string" ? p.decision_reason : undefined,
    code_snippet: typeof p.code_snippet === "string" ? p.code_snippet : undefined,
  };
}

export function EnvelopeCard({ env }: { env: ReplyEnvelope }) {
  useLocale();
  const payload = pickKindPayload(env);
  return <KindCard env={env} payload={payload} />;
}

function KindCard({
  env,
  payload,
}: {
  env: ReplyEnvelope;
  payload: ReturnType<typeof pickKindPayload>;
}) {
  switch (env.kind) {
    case "session_started":
      return (
        <CenteredChip
          icon={<Flag size={12} />}
          label={t("envelope_session_started")}
          accent={NEUTRAL_ACCENT}
          subtitle={payload.description}
        />
      );
    case "session_submitted":
      return (
        <CenteredChip
          icon={<Flag size={12} />}
          label={t("envelope_session_submitted")}
          accent={NEUTRAL_ACCENT}
          subtitle={payload.description}
        />
      );
    case "plan_mode_entered":
      return (
        <CenteredChip
          icon={<Clipboard size={12} />}
          label={t("envelope_plan_in")}
          accent={NEUTRAL_ACCENT}
          subtitle={payload.description}
        />
      );
    case "plan_mode_exited":
      return (
        <CenteredChip
          icon={<Clipboard size={12} />}
          label={t("envelope_plan_out")}
          accent={NEUTRAL_ACCENT}
          subtitle={payload.description}
        />
      );
    case "tool_use_proposed":
      return (
        <SideBubble
          layout={AI_SIDE}
          who={t("ai_role")}
          icon={iconForTool(payload.tool_name)}
          title={
            payload.tool_name
              ? t("envelope_propose_with_tool", { params: { tool: payload.tool_name } })
              : t("envelope_propose_tool")
          }
          summary={payload.summary}
          description={payload.description}
        />
      );
    case "tool_result":
      return (
        <SideBubble
          layout={AI_SIDE}
          who={t("ai_role")}
          icon={<Wrench size={13} strokeWidth={2} />}
          title={t("envelope_tool_result")}
          summary={payload.summary}
          description={payload.description}
          muted
        />
      );
    case "turn_completed":
      return (
        <SideBubble
          layout={CANDIDATE_SIDE}
          who={t("role_engineer")}
          icon={<CornerDownLeft size={13} strokeWidth={2} />}
          title={t("envelope_reasoning")}
          description={payload.description}
        />
      );
    case "candidate_approved":
      return (
        <DecisionPill
          icon={<CheckCircle2 size={13} strokeWidth={2} />}
          label={t("envelope_approved")}
          accent={CANDIDATE_ACCENT}
          reason={payload.decision_reason}
          description={payload.description}
        />
      );
    case "candidate_rejected":
      return (
        <DecisionPill
          icon={<XCircle size={13} strokeWidth={2} />}
          label={t("envelope_rejected")}
          accent={DANGER_ACCENT}
          reason={payload.decision_reason}
          description={payload.description}
        />
      );
    case "candidate_pushed_back":
      return (
        <DecisionPill
          icon={<CornerDownLeft size={13} strokeWidth={2} />}
          label={t("envelope_pushed_back")}
          accent={WARNING_ACCENT}
          reason={payload.decision_reason}
          description={payload.description}
        />
      );
    case "test_executed":
      return (
        <FullCard
          icon={<PlayCircle size={14} strokeWidth={2} color={AI_ACCENT} />}
          title={t("envelope_tests_executed")}
          accent={AI_ACCENT}
          summary={payload.summary}
          description={payload.description}
          snippet={payload.code_snippet}
        />
      );
    case "self_check_artifact":
      return (
        <FullCard
          icon={<FileSearch size={14} strokeWidth={2} color={CANDIDATE_ACCENT} />}
          title={t("envelope_self_check")}
          accent={CANDIDATE_ACCENT}
          summary={payload.summary}
          description={payload.description}
          snippet={payload.code_snippet}
        />
      );
    case "candidate_reverted_edit":
      return (
        <DecisionPill
          icon={<Undo2 size={13} strokeWidth={2} />}
          label={t("envelope_reverted")}
          accent={WARNING_ACCENT}
          reason={payload.decision_reason}
          description={payload.description}
        />
      );
    default:
      // Bookkeeping kinds the generator is told to avoid.
      return <MinorLine label={env.kind} detail={payload.summary ?? payload.description} />;
  }
}
