import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import type { ComponentPropsWithoutRef } from 'react';
import MFAPage from '../app/mfa/page';

const state = vi.hoisted(() => ({ replace: vi.fn(), refresh: vi.fn() }));
vi.mock('next/navigation', () => ({ useRouter: () => ({ replace: state.replace }) }));
vi.mock('next/link', () => ({ default: (props: ComponentPropsWithoutRef<'a'>) => <a {...props} /> }));
vi.mock('../components/auth-provider', () => ({ useAuth: () => ({ refresh: state.refresh }) }));
afterEach(() => {
  cleanup(); vi.unstubAllGlobals(); sessionStorage.clear(); vi.clearAllMocks();
  window.history.replaceState({}, '', '/');
});

test.each([401, 503])('failed MFA request (%s) requires fresh sign-in, never reuses challenge', async status => {
  window.history.replaceState({}, '', '/mfa?returnTo=%2Forganisations');
  sessionStorage.setItem('campaign_mfa_challenge', 'synthetic-challenge');
  const fetchMock = vi.fn(async () => new Response(JSON.stringify({ error: 'MFA_FAILED' }), { status, headers: { 'content-type': 'application/json' } }));
  vi.stubGlobal('fetch', fetchMock);
  render(<MFAPage />);
  fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } });
  fireEvent.click(screen.getByRole('button', { name: 'Verify and continue' }));
  expect(await screen.findByText(/start sign in again/i, {selector:'[role=alert]'})).toBeTruthy();
  expect(sessionStorage.getItem('campaign_mfa_challenge')).toBeNull();
  expect((screen.getByRole('button', { name: 'Verify and continue' }) as HTMLButtonElement).disabled).toBe(true);
  expect(fetchMock).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole('button', { name: 'Start sign in again' }));
  expect(state.replace).toHaveBeenCalledWith('/login?returnTo=%2Forganisations');
  expect(state.refresh).not.toHaveBeenCalled();
});

test('valid verification still clears challenge and refreshes authorised destination', async () => {
  window.history.replaceState({}, '', '/mfa?returnTo=%2Forganisations');
  sessionStorage.setItem('campaign_mfa_challenge', 'synthetic-challenge');
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } })));
  state.refresh.mockResolvedValue({ permissions: ['organisation.read'] });
  render(<MFAPage />);
  fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } });
  fireEvent.click(screen.getByRole('button', { name: 'Verify and continue' }));
  await waitFor(() => expect(state.replace).toHaveBeenCalledWith('/organisations'));
  expect(sessionStorage.getItem('campaign_mfa_challenge')).toBeNull();
});
