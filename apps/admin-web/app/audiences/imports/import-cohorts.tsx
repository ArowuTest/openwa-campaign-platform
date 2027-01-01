'use client';

import Link from 'next/link';
import { useEffect, useRef, useState } from 'react';
import { apiRequest, collectBoundedPages, type ListEnvelope } from '../../../lib/api';
import { filterGroupsEqual, type FilterGroup } from '../../../lib/audience-builder-model';

type Source = { id: string; organisationId: string; sourceName: string };
type Segment = { id: string; organisationId: string; name: string; status: string; definition: FilterGroup };

export function ImportCohorts({ source }: { source: Source }) {
  const [wholeId, setWholeId] = useState('');
  const [count, setCount] = useState('1');
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const [saved, setSaved] = useState<{ id: string; name: string }[]>([]);
  const active = useRef(true);
  const working = useRef(false);
  useEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);

  async function prepare(total = Number(count)) {
    if (!Number.isInteger(total) || total < 1 || total > 32 || working.current) return;
    working.current = true;
    setBusy(true);
    setWholeId('');
    setMessage('');
    setSaved([]);
    const confirmed: typeof saved = [];
    try {
      const inventory = await collectBoundedPages<Segment>((cursor) =>
        apiRequest<ListEnvelope<Segment>>('/v1/segments?organisationId=' + encodeURIComponent(source.organisationId) +
          '&limit=100' + (cursor ? '&cursor=' + encodeURIComponent(cursor) : '')), 20);
      for (let part = 1; part <= total && active.current; part++) {
        // The first name serialises competing split sizes through the server's
        // unique active segment name constraint. Never overwrite an existing rule.
        const name = source.sourceName.slice(0, 45) + ' · ' + source.id + ' · group ' + part;
        const definition: FilterGroup = { join: 'AND', rules: [{ definitionCode: 'IMPORT_COHORT',
          operator: 'equals', values: [source.id + '/' + part + '/' + total] }] };
        const matches = (item: Segment) => item.organisationId === source.organisationId &&
          item.name === name && item.status === 'ACTIVE' && filterGroupsEqual(item.definition, definition);
        const found = inventory.find(item => item.organisationId === source.organisationId &&
          item.name === name && item.status !== 'ARCHIVED');
        if (found && !matches(found)) throw new Error('A saved group has a different split or was edited. Review it in Audience builder before continuing.');
        const result = found ?? await apiRequest<Segment>('/v1/segments', { method: 'POST', body: JSON.stringify({
          organisationId: source.organisationId, name, description: 'Group ' + part + ' of ' + total + ' from reviewed upload ' + source.id, definition
        }) });
        if (!result.id || !matches(result)) throw new Error('The saved group did not match the requested upload. Review the segment in Audience builder.');
        if (total === 1 && active.current) setWholeId(result.id);
        confirmed.push({ id: result.id, name: result.name });
        if (active.current) setSaved([...confirmed]);
      }
      if (active.current) setMessage(total === 1 ? 'Upload ready for an eligibility check. No messages have been sent.' : 'All ' + total + ' groups are saved. No messages have been sent.');
    } catch (cause) {
      if (active.current) setMessage((cause instanceof Error ? cause.message : 'Could not prepare groups.') +
        ' Confirmed ' + confirmed.length + ' of ' + total + '. Retry with the same group count to reuse saved groups.');
    } finally {
      working.current = false;
      if (active.current) setBusy(false);
    }
  }

  return <section className="card form-stack" aria-labelledby="upload-cohort-heading">
    <h2 id="upload-cohort-heading">Use this upload</h2>
    <p>Check who can receive the message after consent, opt-outs and frequency limits are applied.</p>
    <button className="primary" type="button" disabled={busy} onClick={() => void prepare(1)}>
      {busy ? 'Preparing...' : 'Use entire upload'}
    </button>
    <details>
    <summary>Split into separate groups (optional)</summary>
    <label>Number of groups<input type="number" min="1" max="32" step="1" value={count} disabled={busy}
      onChange={e => { setWholeId(''); setCount(e.target.value); setSaved([]); setMessage(''); }} /></label>
    <button className="primary" type="button" disabled={busy || !Number.isInteger(Number(count)) || Number(count) < 1 || Number(count) > 32}
      onClick={() => void prepare()}>{busy ? 'Preparing groups…' : 'Prepare groups'}</button>
    </details>
    {message && <p role="status">{message}</p>}
    {wholeId && <Link className="text-link" href={'/audiences/builder?' + new URLSearchParams({ upload: source.id, segment: wholeId })}>Check eligible recipients</Link>}
    {!wholeId && saved.length > 0 && <><ul>{saved.map(({ id, name }, index) => <li key={id}>
        {name}{' '}
        {!busy && saved.length === Number(count) && <Link className="text-link" href={'/audiences/builder?' + new URLSearchParams({
          upload: source.id, segment: id, cohort: (index + 1) + '/' + saved.length
        })}>Check eligible recipients for group {index + 1} of {saved.length}</Link>}
      </li>)}</ul>
      <p><Link href="/campaigns">Create a draft campaign</Link> for each group, choose its sender pool, then move the draft to audience building. Once all groups are saved, use the matching eligibility link above, estimate the group and attach its snapshot to that campaign.</p>
      <p>After approval, release each campaign from its workspace and monitor its send, delivery and failure counts there.</p></>}
  </section>;
}
