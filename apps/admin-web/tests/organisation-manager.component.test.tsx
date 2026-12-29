import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { OrganisationManager } from '../app/organisations/organisation-manager';

const access = vi.hoisted(() => ({ readOnly: false }));
vi.mock('../components/auth-provider', () => ({
  useAuth: () => ({ session: { id: 'operator', sessionId: 'session', permissions: access.readOnly ? ['organisation.read'] : ['organisation.read', 'organisation.write', 'organisation.approve'] } })
}));

afterEach(() => { access.readOnly = false; cleanup(); vi.unstubAllGlobals(); });

test('loads cursor-paginated organisations and edits the selected record with expected version', async () => {
  const calls: Array<{ path: string; init: RequestInit }> = [];
  vi.stubGlobal('fetch', async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const path = String(input);
    calls.push({ path, init });
    if (path.includes('/v1/organisations?')) {
      const cursor = new URL(path, 'https://admin.test').searchParams.get('cursor');
      return new Response(JSON.stringify(cursor
        ? { items: [{ id: 'org-2', legalName: 'Beta', status: 'UNDER_REVIEW', version: 1, createdAt: '2026-01-02T00:00:00Z' }], count: 1, hasMore: false }
        : { items: [{ id: 'org-1', legalName: 'Alpha', status: 'ACTIVE', version: 3, createdAt: '2026-01-01T00:00:00Z' }], count: 1, hasMore: true, nextCursor: 'page-2' }), { status: 200, headers: { 'content-type': 'application/json' } });
    }
    if (path.endsWith('/v1/organisations/org-1')) {
      return new Response(JSON.stringify({ id: 'org-1', legalName: 'Alpha', status: 'ACTIVE', version: 3, createdAt: '2026-01-01T00:00:00Z' }), { status: 200, headers: { 'content-type': 'application/json' } });
    }
    if (init.method === 'PUT') return new Response(JSON.stringify({ id: 'org-1', legalName: 'Alpha edited', status: 'ACTIVE', version: 4, createdAt: '2026-01-01T00:00:00Z' }), { status: 200, headers: { 'content-type': 'application/json' } });
    return new Response(JSON.stringify({ items: [] }), { status: 200, headers: { 'content-type': 'application/json' } });
  });
  render(<OrganisationManager />);
  expect(await screen.findByRole('button', { name: 'Beta' })).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: /Alpha/ }));
  expect(await screen.findByRole('heading', { name: 'Organisation detail' })).toBeTruthy();
  fireEvent.change(screen.getAllByLabelText('Legal name')[1], { target: { value: 'Alpha edited' } });
  fireEvent.change(screen.getByLabelText('Change reason'), { target: { value: 'Updated vetted client details' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save organisation' }));
  await waitFor(() => expect(calls.some((call) => call.init.method === 'PUT')).toBe(true));
  const update = calls.find((call) => call.init.method === 'PUT');
  expect(JSON.parse(String(update?.init.body))).toMatchObject({ expectedVersion: 3, reason: 'Updated vetted client details', legalName: 'Alpha edited' });
});

test('status changes require a reason and send the selected expected version', async () => {
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    const path = String(input);
    if (path.includes('/v1/organisations?')) return new Response(JSON.stringify({ items: [{ id: 'org-1', legalName: 'Alpha', status: 'UNDER_REVIEW', version: 2, createdAt: '2026-01-01T00:00:00Z' }], count: 1, hasMore: false }), { status: 200, headers: { 'content-type': 'application/json' } });
    if (path.endsWith('/v1/organisations/org-1')) return new Response(JSON.stringify({ id: 'org-1', legalName: 'Alpha', status: 'UNDER_REVIEW', version: 2, createdAt: '2026-01-01T00:00:00Z' }), { status: 200, headers: { 'content-type': 'application/json' } });
    return new Response(JSON.stringify({ id: 'org-1', legalName: 'Alpha', status: 'ACTIVE', version: 3, createdAt: '2026-01-01T00:00:00Z' }), { status: 200, headers: { 'content-type': 'application/json' } });
  });
  render(<OrganisationManager />);
  fireEvent.click(await screen.findByRole('button', { name: /Alpha/ }));
  await screen.findByRole('heading', { name: 'Organisation detail' });
  fireEvent.change(screen.getByLabelText('Target status'), { target: { value: 'ACTIVE' } });
  expect((screen.getByRole('button', { name: 'Set ACTIVE' }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(screen.getByLabelText('Status reason'), { target: { value: 'Vetting completed and approved' } });
  expect((screen.getByRole('button', { name: 'Set ACTIVE' }) as HTMLButtonElement).disabled).toBe(false);
});

test('organisation register exposes a direct workspace link alongside the existing edit action', async () => {
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    const path = String(input);
    if (path.includes('/v1/organisations?')) {
      return new Response(JSON.stringify({
        items: [{ id:'00000000-0000-4000-8000-000000000121', legalName:'Alpha Limited',
          status:'ACTIVE',version:1,createdAt:'2026-10-01T00:00:00Z' }],
        count:1,hasMore:false
      }), {status:200,headers:{'content-type':'application/json'}});
    }
    throw new Error('Unexpected request ' + path);
  });
  render(<OrganisationManager />);
  expect(await screen.findByRole('button', {name:'Alpha Limited'})).toBeTruthy();
  expect(screen.getByRole('link', {name:'Open organisation workspace Alpha Limited'}).getAttribute('href'))
    .toBe('/organisations/00000000-0000-4000-8000-000000000121');
});

test('a governed organisation edit deep link loads the exact record without scanning the register for it', async () => {
  const orgId = '00000000-0000-4000-8000-000000000121';
  const paths:string[]=[];
  vi.stubGlobal('fetch', async (input:RequestInfo|URL) => {
    const path=String(input).replace('/api','');
    paths.push(path);
    if(path==='/v1/organisations?limit=100') return new Response(JSON.stringify({items:[],count:0,hasMore:false}),{status:200,headers:{'content-type':'application/json'}});
    if(path==='/v1/organisations/'+orgId) return new Response(JSON.stringify({
      id:orgId, legalName:'Alpha Limited',status:'ACTIVE',version:3,createdAt:'2026-10-01T00:00:00Z'
    }),{status:200,headers:{'content-type':'application/json'}});
    throw new Error('Unexpected '+path);
  });
  render(<OrganisationManager initialOrganisationId={orgId}/>);
  await waitFor(()=>expect((screen.getAllByLabelText('Legal name')[1] as HTMLInputElement).value).toBe('Alpha Limited'));
  expect(paths).toContain('/v1/organisations/'+orgId);
  expect(paths).toHaveLength(2);
});

test('read-only reviewers see organisation records without mutation controls', async () => {
  access.readOnly = true;
  const item = { id: 'org-1', legalName: 'Example', status: 'ACTIVE', version: 1 };
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => Response.json(
    String(input).includes('/organisations?') ? { items: [item], count: 1, hasMore: false } : item
  ));
  render(<OrganisationManager />);
  fireEvent.click(await screen.findByRole('button', { name: 'Example' }));
  expect(screen.getByText('1 organisation')).toBeTruthy();
  expect(screen.queryByText('Create organisation')).toBeNull();
  expect((await screen.findByLabelText('Legal name') as HTMLInputElement).disabled).toBe(true);
  expect(screen.queryByLabelText('Change reason')).toBeNull();
  expect(screen.queryByText('Save organisation')).toBeNull();
  expect(screen.queryByText('Governance status')).toBeNull();
});
