package newsletter

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// staffAlerts tells each of the staff what they asked to hear about, at most every
// ten minutes. An author hears of comments on their own posts, an editor of all.
func (s *Sender) staffAlerts(ctx context.Context) error {
	// Others write these times by their own clocks, so stay a little behind now.
	// Whoever already gets the blog's own alerts at the same address is not told twice.
	rows, err := s.Pool.Query(ctx, `WITH due AS (
			SELECT p.*, now() - interval '10 seconds' AS upto, p.role IN ('owner','administrator','editor') AS edits, p.role IN ('owner','administrator') AS runs,
				EXISTS (SELECT 1 FROM newsletter_settings n WHERE n.workspace_id=p.workspace_id AND lower(n.alert_to)=p.email AND n.comments_told IS NOT NULL) AS hears,
				EXISTS (SELECT 1 FROM newsletter_settings n WHERE n.workspace_id=p.workspace_id AND lower(n.alert_to)=p.email AND n.sign_ups_told IS NOT NULL) AS counts
			FROM staff p WHERE p.removed_at IS NULL AND (p.alerted_at IS NULL OR p.alerted_at < now() - interval '10 minutes')
				AND COALESCE(p.comments_told, p.sign_ups_told, p.requests_told, p.answers_told) IS NOT NULL
			FOR UPDATE SKIP LOCKED),
		news AS (SELECT d.id, d.email, d.upto,
			ARRAY(SELECT c.name || ' on "' || o.title || E'":\n' || c.body FROM comments c JOIN owned_blog_posts o ON o.id=c.post_id
				WHERE c.workspace_id=d.workspace_id AND NOT d.hears AND c.created_at > d.comments_told AND c.created_at <= d.upto
					AND (d.edits OR o.document->'metadata'->'authors' ? d.slug) ORDER BY c.id LIMIT 20) AS comments,
			ARRAY(SELECT COALESCE((SELECT COALESCE(NULLIF(w.name,''), w.email) FROM staff w WHERE w.workspace_id=q.workspace_id AND w.subject<>'' AND 'oidc:' || w.subject = q.requested_by_id LIMIT 1), q.requested_by_id)
					|| ' asks to publish "' || COALESCE(NULLIF(r.document->'metadata'->>'title',''), a.title) || '".'
				FROM publication_requests q JOIN content_assets a ON a.id=q.asset_id JOIN content_revisions r ON r.id=q.revision_id
				WHERE q.workspace_id=d.workspace_id AND d.edits AND q.status='pending' AND q.created_at > d.requests_told AND q.created_at <= d.upto
				ORDER BY q.id LIMIT 20) AS requests,
			ARRAY(SELECT '"' || COALESCE(NULLIF(r.document->'metadata'->>'title',''), a.title) || '" was ' || CASE q.status WHEN 'approved' THEN 'approved.' ELSE 'not approved.' END
				FROM publication_requests q JOIN content_assets a ON a.id=q.asset_id JOIN content_revisions r ON r.id=q.revision_id
				WHERE q.workspace_id=d.workspace_id AND d.subject<>'' AND q.requested_by_id='oidc:' || d.subject AND q.status IN ('approved','rejected')
					AND q.decided_at > d.answers_told AND q.decided_at <= d.upto ORDER BY q.id LIMIT 20) AS answers,
			(SELECT count(*) FROM newsletter_subscribers n WHERE n.workspace_id=d.workspace_id AND d.runs AND NOT d.counts AND NOT n.imported
				AND n.confirmed_at > d.sign_ups_told AND n.confirmed_at <= d.upto) AS sign_ups
			FROM due d),
		told AS (UPDATE staff t SET alerted_at=now(), comments_told=CASE WHEN t.comments_told IS NOT NULL THEN n.upto END, sign_ups_told=CASE WHEN t.sign_ups_told IS NOT NULL THEN n.upto END,
				requests_told=CASE WHEN t.requests_told IS NOT NULL THEN n.upto END, answers_told=CASE WHEN t.answers_told IS NOT NULL THEN n.upto END
			FROM news n WHERE t.id=n.id AND (cardinality(n.comments)+cardinality(n.requests)+cardinality(n.answers) > 0 OR n.sign_ups > 0))
		SELECT email, comments, requests, answers, sign_ups FROM news WHERE cardinality(comments)+cardinality(requests)+cardinality(answers) > 0 OR sign_ups > 0`)
	if err != nil {
		return err
	}
	type due struct {
		To                          string
		Comments, Requests, Answers []string
		SignUps                     int
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	for _, d := range list {
		var parts []string
		var b strings.Builder
		add := func(n int, what, where string, lines []string) {
			if n == 0 {
				return
			}
			parts = append(parts, count(n, what))
			b.WriteString(where + "\n\n")
			for _, l := range lines {
				b.WriteString(l + "\n\n")
			}
		}
		add(len(d.Requests), "publishing request", "Waiting for you in the editor, under Approvals:", d.Requests)
		add(len(d.Answers), "answer", "An editor decided:", d.Answers)
		add(len(d.Comments), "new comment", "New comments:", d.Comments)
		add(d.SignUps, "new subscriber", count(d.SignUps, "new subscriber")+" confirmed.", nil)
		b.WriteString("You can turn these emails off in the editor, under Your profile.\n")
		if err := s.Mail.Send(ctx, Message{To: d.To, Subject: s.Title + ": " + strings.Join(parts, ", "), Text: b.String()}); err != nil {
			s.Log.WarnContext(ctx, "staff alert not sent", "err", err.Error())
		}
	}
	return nil
}
