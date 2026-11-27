import { useState } from 'react';
import { Badge, Button, Input, Loading, Notice, Panel, TextArea } from './ui/index.js';
import { ApiError, call, useLoad, type Readiness, type TaskOperation, type TaskResult } from './api.js';

const readOnlyReason = 'Your identity is read-only, so you cannot create tasks.';

// What the follow-up draft says to begin with: the items that are missing or could not be checked. It is only a
// starting point; the coordinator edits it, and nothing is sent until they confirm.
function startingDraft(readiness: Readiness): { title: string; note: string } {
  const open = readiness.checks.filter(check => check.result !== 'ok');
  if (open.length === 0) return { title: '', note: '' };
  return { title: 'Follow up: referral readiness', note: open.map(check => check.message).join(' ') };
}

type Phase =
  | { name: 'editing' }
  | { name: 'confirming'; key: string }
  | { name: 'sending' }
  // The platform did not say whether the task exists. The same key and the same content must be retried.
  | { name: 'uncertain'; key: string; title: string; note: string }
  | { name: 'done'; result: TaskResult };

type Props = { token: string; id: string; canWrite: boolean; readiness: Readiness };

export function TaskPanel({ token, id, canWrite, readiness }: Props) {
  const path = `/api/referrals/${encodeURIComponent(id)}/tasks`;
  const [operations, reload] = useLoad<{ operations: TaskOperation[] }>(token, path);
  const [draft, setDraft] = useState(() => startingDraft(readiness));
  const [phase, setPhase] = useState<Phase>({ name: 'editing' });
  const [problem, setProblem] = useState<string | null>(null);

  const ready = draft.title.trim() !== '' && draft.note.trim() !== '';

  // send creates the task. The key identifies this one confirmation: sending the same key again (after an unknown
  // outcome) can never create a second task.
  async function send(key: string, title: string, note: string) {
    setPhase({ name: 'sending' });
    setProblem(null);
    try {
      const result = await call<TaskResult>(token, path, { method: 'POST', headers: { 'Idempotency-Key': key }, body: { title, note } });
      setPhase({ name: 'done', result });
      reload();
    } catch (error) {
      const failure = error as ApiError;
      if (failure.code === 'outcome_unknown' || failure.code === 'network') {
        setPhase({ name: 'uncertain', key, title, note });
      } else {
        // A clear refusal: nothing was created. Go back to the draft; the next confirmation gets a fresh key.
        setProblem(failure.message);
        setPhase({ name: 'editing' });
      }
      reload();
    }
  }

  const busy = phase.name === 'sending';
  const uncertain = phase.name === 'uncertain' ? phase : null;

  return (
    <Panel title="Follow-up task">
      {!canWrite && <Notice>{readOnlyReason}</Notice>}
      {problem && <Notice kind="error">The task was not created: {problem}</Notice>}

      {phase.name === 'done' ? (
        <>
          <Notice>
            Task created. Receipt: <strong>{phase.result.task.id}</strong> — “{phase.result.task.title}”.
            {phase.result.replayed && ' This confirmation had already been received, so no second task was created.'}
          </Notice>
          <Button variant="secondary" onClick={() => { setPhase({ name: 'editing' }); setDraft({ title: '', note: '' }); }}>Prepare another task</Button>
        </>
      ) : uncertain ? (
        <>
          <Notice kind="error">
            We do not know whether this task was created: the platform did not confirm. It is not shown as created. Check again
            to send the same request; a task is never created twice.
          </Notice>
          <p><strong>{uncertain.title}</strong><br />{uncertain.note}</p>
          <Button onClick={() => send(uncertain.key, uncertain.title, uncertain.note)}>Check again</Button>
        </>
      ) : phase.name === 'confirming' ? (
        <>
          <p>Create this task for referral {id}?</p>
          <p><strong>{draft.title.trim()}</strong><br />{draft.note.trim()}</p>
          <Button onClick={() => send(phase.key, draft.title.trim(), draft.note.trim())}>Confirm and create task</Button>{' '}
          <Button variant="secondary" onClick={() => setPhase({ name: 'editing' })}>Back to editing</Button>
        </>
      ) : (
        <>
          <Input label="Task title" value={draft.title} maxLength={200} disabled={!canWrite || busy} onChange={event => setDraft({ ...draft, title: event.target.value })} />
          <TextArea label="Task note" rows={3} value={draft.note} maxLength={2000} disabled={!canWrite || busy} onChange={event => setDraft({ ...draft, note: event.target.value })} />
          <Button disabled={!canWrite || !ready || busy} onClick={() => setPhase({ name: 'confirming', key: crypto.randomUUID() })}>Review task before confirming</Button>
          {canWrite && !ready && <p className="muted small">Enter a title and a note to continue.</p>}
          <p className="muted small">Nothing is created until you confirm on the next step.</p>
        </>
      )}

      <h3>Task history</h3>
      {operations.state === 'loading' && <Loading>Loading tasks…</Loading>}
      {operations.state === 'error' && <Notice kind="error">Could not load task history: {operations.error.message}</Notice>}
      {operations.state === 'ready' && (
        operations.data.operations.length === 0 ? (
          <p className="muted">No tasks have been requested for this referral.</p>
        ) : (
          <ul className="checks">
            {operations.data.operations.map((op, index) => (
              <li key={op.idempotencyKey ?? `${op.createdAt}-${index}`}>
                <Badge tone={op.state === 'confirmed' ? 'success' : 'neutral'}>{stateLabel[op.state]}</Badge> <strong>{op.title}</strong>
                {op.task && <> — receipt {op.task.id}</>}
                {op.state === 'rejected' && <> — refused by the platform; nothing was created</>}
                {(op.state === 'uncertain' || op.state === 'pending') && op.mine && op.idempotencyKey && canWrite && (
                  <> <Button variant="secondary" disabled={busy} onClick={() => send(op.idempotencyKey!, op.title, op.note)}>Check again</Button></>
                )}
              </li>
            ))}
          </ul>
        )
      )}
    </Panel>
  );
}

const stateLabel: Record<TaskOperation['state'], string> = {
  pending: 'Outcome unknown',
  uncertain: 'Outcome unknown',
  confirmed: 'Created',
  rejected: 'Not created',
};
