import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { AuthProvider, useAuth } from '../components/auth-provider';
import { apiRequest } from '../lib/api';

const session = { id: 'qa-operator', sessionId: 'qa-session', email: 'qa@example.test', displayName: 'QA operator', permissions: ['organisation.read'] };
function response(data: unknown, status = 200) {
  return new Response(JSON.stringify(data), { status, headers: { 'content-type': 'application/json' } });
}
function Probe() {
  const { status, session: current } = useAuth();
  return <><p>{status}</p>{current ? <p>{current.displayName}</p> : null}
    <button onClick={() => { void apiRequest('/v1/organisations/qa/status', { method: 'POST', body: '{}' }).catch(() => undefined); }}>Update organisation</button></>;
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

test('protected mutation rejected for expired session revalidates identity, clears stale operator and never retries mutation', async () => {
  let me = 0; let mutations = 0;
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    if (String(input).endsWith('/auth/me')) return ++me === 1 ? response(session) : response({ error:'AUTHENTICATION_REQUIRED' }, 401);
    mutations++; return response({error:'AUTHENTICATION_REQUIRED'}, 401);
  });
  render(<AuthProvider><Probe /></AuthProvider>);
  await screen.findByText('authenticated');
  fireEvent.click(screen.getByRole('button', { name:'Update organisation' }));
  await screen.findByText('anonymous');
  expect(screen.queryByText('QA operator')).toBeNull();
  expect(me).toBe(2);
  expect(mutations).toBe(1);
});

test('unrelated 401 does not invalidate a valid operator session', async () => {
  let me = 0;
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    if (String(input).endsWith('/auth/me')) { me++; return response(session); }
    return response({error:'MFA_FAILED'}, 401);
  });
  render(<AuthProvider><Probe /></AuthProvider>);
  await screen.findByText('authenticated');
  await act(async () => { fireEvent.click(screen.getByRole('button', { name:'Update organisation' })); });
  expect(screen.getByText('QA operator')).toBeTruthy();
  expect(me).toBe(1);
});

test('initial anonymous response does not recursively revalidate identity', async () => {
  const fetchMock = vi.fn(async () => response({error:'AUTHENTICATION_REQUIRED'}, 401));
  vi.stubGlobal('fetch', fetchMock);
  render(<AuthProvider><Probe /></AuthProvider>);
  await waitFor(() => expect(screen.getByText('anonymous')).toBeTruthy());
  expect(fetchMock).toHaveBeenCalledTimes(1);
});


test('a late successful session read cannot resurrect an expired operator', async () => {
  let me = 0;
  let resolveOlder: ((value: Response) => void) | undefined;
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    if (String(input).endsWith('/auth/me')) {
      me++;
      if (me === 1) return response(session);
      if (me === 2) return new Promise<Response>(resolve => { resolveOlder = resolve; });
      return response({error:'AUTHENTICATION_REQUIRED'}, 401);
    }
    return response({error:'AUTHENTICATION_REQUIRED'}, 401);
  });
  render(<AuthProvider><Probe /></AuthProvider>);
  await screen.findByText('authenticated');
  fireEvent.click(screen.getByRole('button', { name:'Update organisation' }));
  await waitFor(() => expect(resolveOlder).toBeTruthy());
  fireEvent.click(screen.getByRole('button', { name:'Update organisation' }));
  await screen.findByText('anonymous');
  await act(async () => { resolveOlder?.(response(session)); });
  expect(screen.getByText('anonymous')).toBeTruthy();
  expect(screen.queryByText('QA operator')).toBeNull();
});
