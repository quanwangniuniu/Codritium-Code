import { notFound, redirect } from "next/navigation";
import { getSessionReply } from "@/features/reply/server";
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
  const notice =
    run && !run.starter_recorded
      ? t(
          Object.keys(run.starter_files).length > 0
            ? "reply_starter_not_recorded"
            : "reply_starter_unavailable",
        )
      : undefined;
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
        notice={notice}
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
