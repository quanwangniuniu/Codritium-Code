import { notFound, redirect } from "next/navigation";
import { getSessionReply, type SessionReplyResponse } from "@/features/reply/server";
import { unrecordedFiles } from "@/features/reply/lib/session-replay";
import { getSubmission } from "@/features/submissions/server";
import { currentUser } from "@/features/auth/server";
import { ReplyClient } from "@/features/reply/components/ReplyClient";
import { SubmissionTabs } from "@/features/submissions/components/SubmissionTabs";
import { CommentsPanel } from "@/features/problems/components/CommentsPanel";
import { NotesPanel } from "@/features/reply/components/NotesPanel";
import { t } from "@/shared/i18n";

interface ReplyPageProps {
  params: Promise<{ id: string }>;
}

// The candidate's own run for one submission: the session it was submitted
// from, never another attempt at the same problem. The official solution is a
// separate page (/problems/[slug]/reply) reached via the header link.
export async function MyRunReplyPage({ params }: ReplyPageProps) {
  const { id } = await params;

  const user = await currentUser();
  if (!user) redirect("/login");

  const submission = await getSubmission(id);
  if (!submission) notFound();
  if (submission.user_id !== user.id) redirect("/profile");

  const slug = submission.problem_id;

  const run = submission.session_id
    ? await getSessionReply(submission.session_id)
    : null;
  const data = run && {
    envelopes: run.envelopes,
    files: {},
    starterFiles: run.starter_files,
    explanationMd: "",
  };
  const empty = t(run ? "reply_empty_mine" : "reply_no_linked_run");

  return (
    <div className="space-y-4">
      <div className="mx-auto max-w-[1600px] px-6 pt-6">
        <SubmissionTabs submissionId={id} active="reply" />
      </div>
      <ReplyClient
        variant="mine"
        title={t("reply_page_title", { params: { slug } })}
        subtitle={t("reply_subtitle")}
        backHref={`/submissions/${id}`}
        backLabel={t("reply_back_link")}
        data={data}
        warning={run ? starterWarning(run) : undefined}
        notice={run ? noticeFor(run, submission.submitted_files) : undefined}
        emptyReplay={empty}
        emptyAnswer={empty}
        secondaryHref={`/problems/${slug}/reply`}
        secondaryLabel={t("view_official_solution")}
      />
      {run && <NotesPanel sessionId={run.session_id} currentUserId={user.id} />}
      <CommentsPanel problemSlug={slug} currentUserId={user.id} />
    </div>
  );
}

// Set when the replay does not start from the candidate's own starting code.
function starterWarning({ starter_source }: SessionReplyResponse) {
  switch (starter_source) {
    case "session":
      return undefined;
    case "current_problem":
      return { title: t("reply_starter_current_title"), body: t("reply_starter_current") };
    case "unavailable":
      return { title: t("reply_starter_unavailable_title"), body: t("reply_starter_unavailable") };
  }
}

// What else the replay cannot show exactly, if anything.
function noticeFor(
  run: SessionReplyResponse,
  submitted: Record<string, string>,
): string | undefined {
  const notices = [];
  if (run.undo_history_incomplete) notices.push(t("reply_undo_incomplete"));
  if (run.starter_source === "session") {
    const files = unrecordedFiles(run.envelopes, run.starter_files, submitted);
    if (files.length) notices.push(t("reply_submission_differs", { params: { files: files.join(", ") } }));
  }
  return notices.join(" ") || undefined;
}
