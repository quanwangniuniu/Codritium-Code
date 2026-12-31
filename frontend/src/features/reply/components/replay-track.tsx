// Reads a recording into what the replay page steps through.
import type { EventEnvelope } from "@/shared/events/types.gen";
import { extractPatches, type Patch } from "@/features/reply/lib/diff-engine";
import { sessionTrack, toolPath } from "@/features/reply/lib/session-replay";
import { transformForReplay, type ReplyEnvelope } from "@/features/reply/types";
import { EnvelopeCard } from "./EnvelopeCard";
import { SessionEventCard } from "./SessionEventCard";
import type { Step } from "./StepController";

export interface ReplyTrackData<Envelope> {
  envelopes: Envelope[];
  starterFiles: Record<string, string>;
  // final files + prose: meaningful for the official track (answer mode);
  // left empty for a candidate run.
  files: Record<string, string>;
  explanationMd: string;
}

// Which recording this is decides how its envelopes are read.
export type ReplySource =
  | { variant: "official"; data: ReplyTrackData<ReplyEnvelope> | null }
  | { variant: "mine"; data: ReplyTrackData<EventEnvelope> | null };

export interface Track {
  steps: (Step & {
    seq: number;
    path?: string; // the file this step is about
  })[];
  patches: Patch[];
}

// One step for every envelope: nothing that was recorded is left out.
export function buildTrack({ variant, data }: ReplySource): Track {
  if (!data) return { steps: [], patches: [] };
  if (variant === "official") {
    return {
      steps: transformForReplay(data.envelopes).map((env) => ({
        key: `${env.session_id}-${env.seq}`,
        seq: env.seq,
        card: <EnvelopeCard env={env} />,
      })),
      patches: extractPatches(data.envelopes),
    };
  }
  const { steps, patches } = sessionTrack(data.envelopes, data.starterFiles);
  return {
    steps: steps.map((step) => ({
      key: `${step.env.session_id}-${step.env.seq}`,
      seq: step.env.seq,
      path: toolPath(step.proposal),
      card: <SessionEventCard step={step} />,
    })),
    patches,
  };
}
