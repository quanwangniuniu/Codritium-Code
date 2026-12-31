"use client";

// The shapes a replay step can take. EnvelopeCard (official walkthrough) and
// SessionEventCard (a candidate's session) fill them in.

import type { ReactNode } from "react";
import { FileSearch, Pencil, Terminal, Wrench } from "lucide-react";
import { buildRows, KIND_STYLE } from "./DiffViewer";

const MONO = "var(--font-jetbrains-mono), ui-monospace, monospace";

type Side = "ai" | "candidate" | "center" | "full";

interface CardLayout {
  side: Side;
  accent: string;
  background: string;
  border: string;
}

export const AI_ACCENT = "#3b82f6";        // calm blue for AI / tool side
export const CANDIDATE_ACCENT = "#22c55e"; // green for candidate decisions
export const NEUTRAL_ACCENT = "#9ca3af";   // grey for state transitions
export const WARNING_ACCENT = "#f59e0b";   // amber for reverts and pushbacks
export const DANGER_ACCENT = "#ef4444";    // red for rejects

export const AI_SIDE: CardLayout = {
  side: "ai",
  accent: AI_ACCENT,
  background: "rgba(59, 130, 246, 0.08)",
  border: "rgba(59, 130, 246, 0.3)",
};

export const CANDIDATE_SIDE: CardLayout = {
  side: "candidate",
  accent: CANDIDATE_ACCENT,
  background: "rgba(34, 197, 94, 0.08)",
  border: "rgba(34, 197, 94, 0.3)",
};

export function iconForTool(name: string | undefined): ReactNode {
  switch (name) {
    case "FileRead":
      return <FileSearch size={13} strokeWidth={2} />;
    case "FileEdit":
      return <Pencil size={13} strokeWidth={2} />;
    case "RunTests":
      return <Terminal size={13} strokeWidth={2} />;
    default:
      return <Wrench size={13} strokeWidth={2} />;
  }
}

export function CenteredChip({
  icon,
  label,
  accent,
  subtitle,
}: {
  icon: ReactNode;
  label: string;
  accent: string;
  subtitle?: string;
}) {
  return (
    <div className="flex flex-col items-center gap-1">
      <span
        style={{
          display: "inline-flex",
          alignItems: "center",
          gap: 5,
          padding: "3px 10px",
          borderRadius: 999,
          background: "var(--surface-2)",
          color: accent,
          fontSize: 11,
          fontWeight: 600,
          letterSpacing: 0.3,
          textTransform: "uppercase",
        }}
      >
        {icon}
        {label}
      </span>
      {subtitle && (
        <div
          style={{
            fontSize: 11.5,
            color: "var(--muted)",
            textAlign: "center",
            maxWidth: 440,
            lineHeight: 1.5,
          }}
        >
          {subtitle}
        </div>
      )}
    </div>
  );
}

export function SideBubble({
  layout,
  who,
  icon,
  title,
  summary,
  description,
  muted,
  children,
}: {
  layout: CardLayout;
  who: string;
  icon: ReactNode;
  title: string;
  summary?: string;
  description?: string;
  muted?: boolean;
  children?: ReactNode;
}) {
  const align = layout.side === "candidate" ? "flex-end" : "flex-start";
  return (
    <div style={{ display: "flex", flexDirection: "column", alignItems: align, gap: 4 }}>
      <div
        style={{
          fontSize: 11,
          color: "var(--muted)",
          paddingLeft: 4,
          paddingRight: 4,
        }}
      >
        {who}
      </div>
      <div
        style={{
          maxWidth: "82%",
          background: muted ? "var(--surface-2)" : layout.background,
          border: `1px solid ${layout.border}`,
          borderRadius: 8,
          padding: "9px 12px",
          display: "flex",
          flexDirection: "column",
          gap: 6,
        }}
      >
        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: 6,
            fontSize: 12.5,
            fontWeight: 600,
            color: layout.accent,
          }}
        >
          {icon}
          {title}
        </div>
        {summary && (
          <div
            style={{
              fontSize: 12,
              fontFamily: "var(--font-jetbrains-mono), ui-monospace, monospace",
              color: "var(--ink)",
              background: "var(--surface)",
              padding: "4px 8px",
              borderRadius: 4,
              border: "1px solid var(--divider)",
            }}
          >
            {summary}
          </div>
        )}
        {description && (
          <div className="text-[12.5px] leading-[1.55] text-ink">
            {description}
          </div>
        )}
        {children}
      </div>
    </div>
  );
}

export function DecisionPill({
  icon,
  label,
  accent,
  target,
  reason,
  description,
}: {
  icon: ReactNode;
  label: string;
  accent: string;
  target?: string; // what was decided on
  reason?: string;
  description?: string;
}) {
  return (
    <div className="flex flex-col items-end gap-1">
      <span
        style={{
          display: "inline-flex",
          alignItems: "center",
          gap: 5,
          padding: "3px 10px",
          borderRadius: 999,
          background: `${accent}22`,
          color: accent,
          fontSize: 11,
          fontWeight: 600,
          letterSpacing: 0.3,
          textTransform: "uppercase",
        }}
      >
        {icon}
        {label}
      </span>
      {(target || reason || description) && (
        <div
          style={{
            maxWidth: "82%",
            fontSize: 12.5,
            color: "var(--ink)",
            background: "var(--surface)",
            border: `1px solid ${accent}44`,
            borderRadius: 8,
            padding: "8px 12px",
            lineHeight: 1.55,
            display: "flex",
            flexDirection: "column",
            gap: 4,
          }}
        >
          {target && (
            <div
              className="text-[11.5px] text-muted"
              style={{ fontFamily: MONO, overflowWrap: "anywhere" }}
            >
              {target}
            </div>
          )}
          {reason && (
            <div className="text-[11.5px] text-muted">{reason}</div>
          )}
          {description && <div>{description}</div>}
        </div>
      )}
    </div>
  );
}

export function FullCard({
  icon,
  title,
  accent,
  summary,
  description,
  snippet,
}: {
  icon: ReactNode;
  title: string;
  accent: string;
  summary?: string;
  description?: string;
  snippet?: string;
}) {
  return (
    <div
      style={{
        background: "var(--surface)",
        border: `1px solid ${accent}44`,
        borderRadius: 8,
        padding: "10px 14px",
        display: "flex",
        flexDirection: "column",
        gap: 8,
      }}
    >
      <div
        style={{
          display: "flex",
          alignItems: "center",
          gap: 6,
          fontSize: 12.5,
          fontWeight: 600,
          color: accent,
        }}
      >
        {icon}
        {title}
      </div>
      {summary && (
        <div
          style={{
            fontSize: 12,
            fontFamily: "var(--font-jetbrains-mono), ui-monospace, monospace",
            color: "var(--ink)",
            background: "var(--surface-2)",
            padding: "4px 8px",
            borderRadius: 4,
          }}
        >
          {summary}
        </div>
      )}
      {description && (
        <div className="text-[12.5px] leading-[1.55] text-ink">
          {description}
        </div>
      )}
      {snippet && (
        <pre
          style={{
            background: "var(--surface-2)",
            border: "1px solid var(--divider)",
            borderRadius: 4,
            padding: "8px 10px",
            margin: 0,
            fontSize: 11.5,
            fontFamily: "var(--font-jetbrains-mono), ui-monospace, monospace",
            overflowX: "auto",
            whiteSpace: "pre-wrap",
            wordBreak: "break-word",
          }}
        >
          {snippet}
        </pre>
      )}
    </div>
  );
}

// One quiet line, for bookkeeping the candidate did not act on.
export function MinorLine({ label, detail }: { label: string; detail?: string }) {
  return (
    <div
      className="text-center text-[11px] text-muted"
      style={{ lineHeight: 1.5, overflowWrap: "anywhere" }}
    >
      {label}
      {detail && ` · ${detail}`}
    </div>
  );
}

// Output or other text exactly as it was, scrolling when it is long.
export function TextBlock({ children }: { children: string }) {
  return (
    <pre
      className="reply-scroll"
      style={{
        margin: 0,
        padding: "6px 8px",
        maxHeight: 220,
        overflow: "auto",
        background: "var(--surface)",
        border: "1px solid var(--divider)",
        borderRadius: 4,
        fontFamily: MONO,
        fontSize: 11.5,
        whiteSpace: "pre-wrap",
        overflowWrap: "anywhere",
      }}
    >
      {children}
    </pre>
  );
}

// A block of code rarely ends with a line break. Without one its last line would
// count as changed whenever a line is added after it.
const endLine = (code: string) => (code === "" || code.endsWith("\n") ? code : `${code}\n`);

// The lines an edit removes and adds. Without line numbers: `before` is a piece
// of a file, not all of it.
export function ChangeBlock({ before, after }: { before: string; after: string }) {
  return (
    <div
      className="reply-scroll"
      style={{
        maxHeight: 260,
        overflow: "auto",
        background: "var(--surface)",
        border: "1px solid var(--divider)",
        borderRadius: 4,
        fontFamily: MONO,
        fontSize: 11.5,
        lineHeight: "18px",
      }}
    >
      <div style={{ width: "max-content", minWidth: "100%" }}>
        {buildRows(endLine(before), endLine(after)).map((row, i) => (
          <div key={i} style={{ display: "flex", background: KIND_STYLE[row.kind].bg }}>
            <span
              style={{
                flex: "0 0 auto",
                width: "2ch",
                textAlign: "center",
                color: KIND_STYLE[row.kind].markerColor,
                userSelect: "none",
              }}
            >
              {KIND_STYLE[row.kind].marker}
            </span>
            <span style={{ whiteSpace: "pre", paddingRight: 8 }}>{row.text || " "}</span>
          </div>
        ))}
      </div>
    </div>
  );
}
