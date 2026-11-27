import { useState } from 'react';
import { Button, Loading, Notice, Panel, Select, EmptyState } from './ui/index.js';
import { useLoad, type Session } from './api.js';
import { Worklist } from './Worklist.js';
import { ReferralDetail } from './ReferralDetail.js';

// The test identities. The value is the platform credential sent as the Bearer token; the backend asks the platform
// who it belongs to, so the clinic and role shown below always come from the server, never from this list.
const identities = [
  { token: 'dev-riverside-coordinator', label: 'Riverside · Coordinator' },
  { token: 'dev-riverside-viewer', label: 'Riverside · Read only' },
  { token: 'dev-hillview-coordinator', label: 'Hillview · Coordinator' },
];

export function App() {
  const [token, setToken] = useState(identities[0].token);
  return (
    <>
      <header className="topbar">
        <div className="brand">Referral Workbench<small>Local development environment</small></div>
        <Select label="Test identity" value={token} onChange={event => setToken(event.target.value)}>
          {identities.map(identity => <option key={identity.token} value={identity.token}>{identity.label}</option>)}
        </Select>
      </header>
      <main className="container">
        <div className="intro">
          <div>
            <p className="eyebrow">Care coordination</p>
            <h1>Referral workbench</h1>
            <p className="muted">Review the evidence. Prepare the next step.</p>
          </div>
        </div>
        {/* Keyed by the identity: switching identity discards the whole workbench (selection, drafts, loaded data)
            and aborts its requests, so nothing from one identity can be seen under another. */}
        <Workbench key={token} token={token} />
        <p className="footer">Sample data only. Administrative coordination; no diagnosis or treatment recommendations.</p>
      </main>
    </>
  );
}

function Workbench({ token }: { token: string }) {
  const [session, reloadSession] = useLoad<Session>(token, '/api/session');
  const [selected, setSelected] = useState<string | null>(null);
  const [listVersion, setListVersion] = useState(0);

  if (session.state === 'loading') return <Panel><Loading>Signing in…</Loading></Panel>;
  if (session.state === 'error') {
    return (
      <Panel title="Could not sign in">
        <Notice kind="error">
          {session.error.status === 401 ? 'This credential was not accepted.' : session.error.message}{' '}
          <Button variant="secondary" onClick={reloadSession}>Try again</Button>
        </Notice>
      </Panel>
    );
  }

  const who = session.data;
  return (
    <>
      <p className="muted" data-testid="session">
        Signed in to <strong>{who.clinicName}</strong> as {who.role === 'coordinator' ? 'a coordinator' : 'a read-only user'}.
      </p>
      <div className="grid">
        <Worklist token={token} selected={selected} onSelect={setSelected} refreshKey={listVersion} />
        <div>
          {selected ? (
            <ReferralDetail key={selected} token={token} session={who} id={selected} onReviewSaved={() => setListVersion(v => v + 1)} />
          ) : (
            <Panel title="Referral"><EmptyState title="Select a referral">Choose a referral from the list to see its readiness, letters, review and tasks.</EmptyState></Panel>
          )}
        </div>
      </div>
    </>
  );
}
