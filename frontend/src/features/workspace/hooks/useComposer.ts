"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import {
  isQueueFull,
  returnToInput,
  type SendOutcome,
} from "@/features/workspace/lib/message-queue";

export interface ComposerOptions {
  // While busy, submitted messages are queued and sent one by one as soon
  // as busy flips back to false.
  busy: boolean;
  // Must make `busy` true right away. A message it could not send comes back
  // here (see SendOutcome), so nothing the user wrote is lost.
  onSend: (text: string) => Promise<SendOutcome | void>;
  // How many messages may wait; no limit when left out.
  maxQueued?: number;
  // The backend has no room either: queue nothing more for now.
  backendFull?: boolean;
  // Candidates for @file mentions.
  files?: string[];
  // Blocks submitting and holds the queue (e.g. after the solution was
  // submitted, or while files are out of sync).
  disabled?: boolean;
  // Runs on every accepted submit, before send / queue.
  onSubmitted?: () => void;
}

export type Composer = ReturnType<typeof useComposer>;

const MAX_MENTION_MATCHES = 6;

// Input state shared by the agent chat and the tutor: text, the send
// queue, and @file mention autocomplete.
export function useComposer({
  busy,
  onSend,
  maxQueued,
  backendFull = false,
  files,
  disabled,
  onSubmitted,
}: ComposerOptions) {
  const [text, setText] = useState("");
  const [queue, setQueue] = useState<string[]>([]);
  // Messages handed to onSend and not answered yet. Each may still come back,
  // so it keeps its place in the queue until then.
  const [unanswered, setUnanswered] = useState(0);
  const [mention, setMention] = useState<{ query: string; start: number } | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  const mentionMatches = (() => {
    if (!mention || !files) return [];
    const q = mention.query.toLowerCase();
    return files.filter((f) => f.toLowerCase().includes(q)).slice(0, MAX_MENTION_MATCHES);
  })();
  const mentionOpen = mention !== null && mentionMatches.length > 0;

  const queueFull =
    busy && isQueueFull(queue.length + unanswered, maxQueued, backendFull);

  const deliver = useCallback(
    async (message: string, refused: (message: string) => void) => {
      setUnanswered((n) => n + 1);
      try {
        const outcome = await onSend(message);
        if (outcome === "held") setQueue((q) => [message, ...q]);
        if (outcome === "refused") refused(message);
      } finally {
        setUnanswered((n) => n - 1);
      }
    },
    [onSend],
  );

  // Send the next queued message once the AI is idle, so Enter during a turn
  // behaves like a queue. One that could not be sent keeps its turn.
  useEffect(() => {
    if (busy || disabled || queue.length === 0) return;
    setQueue((q) => q.slice(1));
    void deliver(queue[0], (message) => setQueue((q) => [message, ...q]));
  }, [busy, disabled, queue, deliver]);

  const submit = () => {
    const value = text.trim();
    // No room: the text simply stays in the input.
    if (!value || disabled || queueFull) return;
    setText("");
    setMention(null);
    onSubmitted?.();
    if (busy) {
      setQueue((q) => [...q, value]);
      return;
    }
    void deliver(value, (message) =>
      setText((cur) => returnToInput(message, cur)),
    );
  };

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    submit();
  };

  const handleChange = (e: React.ChangeEvent<HTMLTextAreaElement>) => {
    const next = e.target.value;
    setText(next);
    const cursor = e.target.selectionStart ?? next.length;
    const m = next.slice(0, cursor).match(/@(\S*)$/);
    setMention(m ? { query: m[1], start: cursor - m[0].length } : null);
  };

  const selectMention = (filename: string) => {
    if (!mention) return;
    const before = text.slice(0, mention.start);
    const after = text.slice(textareaRef.current?.selectionStart ?? text.length);
    setText(`${before}@${filename} ${after}`);
    setMention(null);
    requestAnimationFrame(() => {
      const ta = textareaRef.current;
      if (ta) {
        const pos = before.length + filename.length + 2; // @ + name + space
        ta.focus();
        ta.setSelectionRange(pos, pos);
      }
    });
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (mentionOpen) {
      if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
        e.preventDefault();
        selectMention(mentionMatches[0]);
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        setMention(null);
        return;
      }
    }
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      submit();
    }
  };

  return {
    text,
    queue,
    queueFull,
    mentionOpen,
    mentionMatches,
    textareaRef,
    canSubmit: text.trim().length > 0 && !disabled,
    handleSubmit,
    handleChange,
    handleKeyDown,
    selectMention,
  };
}
