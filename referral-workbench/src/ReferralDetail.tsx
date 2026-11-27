import { useState } from 'react';
import { Badge, Button, Loading, Notice, Panel, Select, TextArea } from './ui/index.js';
import { call, useLoad, type ApiError, type Readiness, type ReferralDetail as Detail, type Review, type Session } from './api.js';
import { TaskPanel } from './TaskPanel.js';

const readinessLabel: Record<Readiness['status'], { text: string; tone: 'success' | 'warning' | 'neutral' }> = {
  ready: { text: 'Ready', tone: 'success' },
  needs_information: { text: 'Needs information', tone: 'warning' },
  unknown: { text: 'Unknown', tone: 'neutral' },
};
const checkLabel: Record<string, string> = { reason: 'Referral reason', phone: 'Patient phone', letter: 'Supporting letter' };
const resultLabel: Record<string, string> = { ok: 'OK', missing: 'Missing', unknown: 'Could not be checked' };

export const readOnlyReason = 'Your identity is read-only, so you can read this referral but not save reviews or create tasks.';

type Props = { token: string; session: Session; id: string; onReviewSaved: () => void };

export function ReferralDetail({ token, session, id, onReviewSaved }: Props) {
  const [loaded, reload] = useLoad<Detail>(token, `/api/referrals/${encodeURIComponent(id)}`);

  if (loaded.state === 'loading') return <Panel title="Referral"><Loading>Loading referral…</Loading></Panel>;
  if (loaded.state === 'error') {
    return (
      <Panel title="Referral">
        <Notice kind="error">
          {loaded.error.status === 404 ? 'This referral was not found.' : `Could not load this referral: ${loaded.error.message}`}{' '}
          {loaded.error.status !== 404 && <Button variant="secondary" onClick={reload}>Try again</Button>}
        </Notice>
      </Panel>
    );
  }
  const { referral, patient, documents, readiness, review } = loaded.data;
  const badge = readinessLabel[readiness.status];
  const birthYear = patient?.dateOfBirth.slice(0, 4);

  return (
    <>
      <Panel title={patient?.name ?? 'Patient unavailable'}>
        <div className="detail-title">
          <span className="muted">{referral.id} · {referral.specialty}</span>
          <Badge tone={badge.tone}>{badge.text}</Badge>
        </div>
        {!patient && <Notice kind="error">The patient record could not be loaded, so readiness cannot be confirmed.</Notice>}
        <dl className="facts">
          <div><dt>Born</dt><dd>{birthYear ?? 'Unknown'}</dd></div>
          <div><dt>Received</dt><dd>{referral.receivedAt}</dd></div>
          <div><dt>Phone</dt><dd>{patient?.phone ?? 'Not on file'}</dd></div>
          <div><dt>Reason</dt><dd>{referral.reason || 'Not recorded'}</dd></div>
        </dl>

        <h3>Readiness: {badge.text}</h3>
        <ul className="checks">
          {readiness.checks.map(check => (
            <li key={check.name}>
              <strong>{checkLabel[check.name] ?? check.name}: {resultLabel[check.result] ?? check.result}.</strong> {check.message}
            </li>
          ))}
        </ul>

        <h3>Supporting letters</h3>
        {documents.length === 0 ? (
          <p className="muted">No supporting letters were found for this patient and referral.</p>
        ) : (
          documents.map(letter => (
            <article key={letter.id} className="letter">
              <h4>{letter.title}</h4>
              {/* Letter text is shown as plain text. Reading it never creates anything. */}
              <p>{letter.text}</p>
            </article>
          ))
        )}
        <p className="muted small">Nothing in a letter creates a task. Tasks are created only when you confirm one below.</p>
      </Panel>

      <ReviewForm token={token} id={id} canWrite={session.canWrite} review={review} onSaved={() => { reload(); onReviewSaved(); }} />
      <TaskPanel token={token} id={id} canWrite={session.canWrite} readiness={readiness} />
    </>
  );
}

function ReviewForm({ token, id, canWrite, review, onSaved }: { token: string; id: string; canWrite: boolean; review: Review | null; onSaved: () => void }) {
  const [status, setStatus] = useState<Review['status']>(review?.status ?? 'in_progress');
  const [note, setNote] = useState(review?.note ?? '');
  const [saving, setSaving] = useState(false);
  const [problem, setProblem] = useState<ApiError | null>(null);
  const [saved, setSaved] = useState(false);

  async function save() {
    setSaving(true);
    setProblem(null);
    setSaved(false);
    try {
      await call<Review>(token, `/api/referrals/${encodeURIComponent(id)}/review`, { method: 'PUT', body: { status, note } });
      setSaved(true);
      onSaved();
    } catch (error) {
      setProblem(error as ApiError);
    } finally {
      setSaving(false);
    }
  }

  return (
    <Panel title="Review">
      {review ? (
        <p className="muted small">Last saved by {review.updatedBy} on {new Date(review.updatedAt).toLocaleString()}. Saving replaces this review (the last save wins).</p>
      ) : (
        <p className="muted small">No review has been saved yet.</p>
      )}
      <Select label="Review status" value={status} disabled={!canWrite || saving} onChange={event => setStatus(event.target.value as Review['status'])}>
        <option value="in_progress">In progress</option>
        <option value="reviewed">Reviewed</option>
      </Select>
      <TextArea label="Review note" rows={4} value={note} disabled={!canWrite || saving} onChange={event => setNote(event.target.value)} />
      <Button onClick={save} disabled={!canWrite || saving} aria-describedby={canWrite ? undefined : 'review-reason'}>{saving ? 'Saving…' : 'Save review'}</Button>
      {!canWrite && <p id="review-reason" className="muted small">{readOnlyReason}</p>}
      {saved && <Notice>Review saved.</Notice>}
      {problem && <Notice kind="error">Could not save the review: {problem.message}</Notice>}
    </Panel>
  );
}
