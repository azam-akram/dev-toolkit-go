import { useEffect, useRef, useState } from 'react';
import { Badge, Button, EmptyState, Input, Loading, Notice, Panel, Table } from './ui/index.js';
import { call, isAbort, type ApiError, type ReviewStatus, type Worklist as WorklistData } from './api.js';

const reviewLabel: Record<ReviewStatus, string> = { not_started: 'Not started', in_progress: 'In progress', reviewed: 'Reviewed' };

// How old the referral data is, in words a coordinator can act on.
function freshness(cache: WorklistData['cache'], now: number): string {
  if (cache.status === 'unavailable') return 'The cache is unavailable, so this list was loaded live from the platform.';
  const seconds = Math.max(0, Math.round((now - new Date(cache.fetchedAt).getTime()) / 1000));
  const source = cache.status === 'hit' ? 'from the cache' : 'live from the platform';
  return `Referral data loaded ${seconds} s ago (${source}). It can lag the platform by up to ${cache.ttlSeconds} s; review status is always current.`;
}

type Props = {
  token: string;
  selected: string | null;
  onSelect: (id: string) => void;
  // Bumped by the parent when something changed that the list shows (a saved review).
  refreshKey: number;
};

export function Worklist({ token, selected, onSelect, refreshKey }: Props) {
  const [typed, setTyped] = useState('');
  const [query, setQuery] = useState('');
  // Refresh asks the backend to skip its cache for the next fetch only, so a later search is served normally.
  const [fetches, setFetches] = useState(0);
  const forceNext = useRef(false);
  const refresh = () => {
    forceNext.current = true;
    setFetches(n => n + 1);
  };
  const [view, setView] = useState<{ state: 'loading' } | { state: 'error'; error: ApiError } | { state: 'ready'; data: WorklistData }>({ state: 'loading' });
  const [now, setNow] = useState(() => Date.now());

  // Wait for a pause in typing before searching.
  useEffect(() => {
    const timer = setTimeout(() => setQuery(typed.trim()), 250);
    return () => clearTimeout(timer);
  }, [typed]);

  useEffect(() => {
    const controller = new AbortController();
    const params = new URLSearchParams();
    if (query) params.set('q', query);
    if (forceNext.current) params.set('refresh', 'true');
    forceNext.current = false;
    const path = `/api/referrals${params.size ? `?${params}` : ''}`;
    // Keep showing the previous list while a new one loads, so searching does not flash the whole panel.
    setView(previous => (previous.state === 'ready' ? previous : { state: 'loading' }));
    call<WorklistData>(token, path, { signal: controller.signal }).then(
      data => {
        setNow(Date.now());
        setView({ state: 'ready', data });
      },
      error => {
        if (!isAbort(error)) setView({ state: 'error', error: error as ApiError });
      },
    );
    return () => controller.abort();
  }, [token, query, fetches, refreshKey]);

  // The "loaded N s ago" text ticks.
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 5000);
    return () => clearInterval(timer);
  }, []);

  return (
    <Panel title="Incoming referrals" aria-busy={view.state === 'loading'}>
      <div className="toolbar">
        <Input label="Search referrals" type="search" value={typed} onChange={event => setTyped(event.target.value)} placeholder="Patient, reason, specialty or ID" />
        <Button variant="secondary" onClick={refresh}>Refresh from platform</Button>
      </div>
      {view.state === 'loading' && <Loading>Loading referrals…</Loading>}
      {view.state === 'error' && (
        <Notice kind="error">
          Could not load referrals: {view.error.message}{' '}
          <Button variant="secondary" onClick={refresh}>Try again</Button>
        </Notice>
      )}
      {view.state === 'ready' && <Rows data={view.data} query={query} selected={selected} onSelect={onSelect} now={now} />}
    </Panel>
  );
}

function Rows({ data, query, selected, onSelect, now }: { data: WorklistData; query: string; selected: string | null; onSelect: (id: string) => void; now: number }) {
  if (data.total === 0) {
    return <EmptyState title="No referrals">There are no referrals for your clinic.</EmptyState>;
  }
  return (
    <>
      <p className="muted small">{freshness(data.cache, now)}</p>
      {data.items.length === 0 ? (
        <EmptyState title="No matching referrals">Nothing matches “{query}”. There are {data.total} referrals in your clinic; clear the search to see them.</EmptyState>
      ) : (
        <Table caption="Incoming referrals">
          <thead>
            <tr><th>Patient</th><th>Specialty</th><th>Review</th><th><span className="sr-only">Action</span></th></tr>
          </thead>
          <tbody>
            {data.items.map(item => (
              <tr key={item.id} aria-current={item.id === selected ? 'true' : undefined} className={item.id === selected ? 'selected' : undefined}>
                <td>{item.patient?.name ?? 'Patient unavailable'}<br /><span className="muted small">{item.id} · {item.reason}</span></td>
                <td>{item.specialty}</td>
                <td><Badge tone={item.reviewStatus === 'reviewed' ? 'success' : 'neutral'}>{reviewLabel[item.reviewStatus]}</Badge></td>
                <td><Button variant="secondary" onClick={() => onSelect(item.id)} aria-label={`Review ${item.id}`}>Review</Button></td>
              </tr>
            ))}
          </tbody>
        </Table>
      )}
    </>
  );
}
