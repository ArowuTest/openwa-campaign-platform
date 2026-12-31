import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import LoginPage from '../app/login/page';
import { authenticatorUri } from '../app/login/operator-setup';

test('authenticator URI preserves the account label and enrolment parameters', () => {
  const key = 'SYNTHETICSECRET';
  const uri = new URL(authenticatorUri('alice+ops@example.test', key));
  expect(uri.protocol).toBe('otpauth:');
  expect(uri.host).toBe('totp');
  expect(uri.pathname).toBe('/Campaign%20Ops:alice%2Bops%40example.test');
  expect([...uri.searchParams]).toEqual([
    ['secret', key], ['issuer', 'Campaign Ops'], ['digits', '6'], ['period', '30']
  ]);
});

const nav = vi.hoisted(() => ({ replace: vi.fn(), push: vi.fn() }));
const refresh = vi.hoisted(() => vi.fn(async () => ({ permissions: ['consent.read'] })));
vi.mock('next/navigation', () => ({ useRouter: () => nav }));
vi.mock('../components/auth-provider', () => ({ useAuth: () => ({ status: 'anonymous', refresh }) }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

test('operator chooses a password and verifies a local QR before refresh', async () => {
  const setup = { token: 'setup-token', secret: 'SYNTHETICSECRET', expiresAt: new Date(Date.now() + 600000).toISOString() };
  const request = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ mfaRequired: true, setup }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  vi.stubGlobal('fetch', request);
  render(<LoginPage />);
  const fill = (name: string, value: string) => fireEvent.change(screen.getByLabelText(name), { target: { value } });
  const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
  fill('Email', 'alice@example.test');
  fill('Password', 'temporary password for test');
  click('Continue securely');
  await screen.findByText('Choose your password');
  expect(nav.push).not.toHaveBeenCalled();
  expect(screen.queryByText(setup.secret)).toBeNull();
  const password = 'a new long operator password';
  fill('New password', password);
  fill('Confirm password', 'mismatch');
  click('Continue to authenticator');
  expect(screen.getByRole('alert').textContent).toContain('do not match');
  fill('Confirm password', password);
  click('Continue to authenticator');
  expect(screen.getByTitle('Authenticator setup QR code')).toBeTruthy();
  expect(screen.getByText(setup.secret)).toBeTruthy();
  expect(JSON.stringify(sessionStorage)).not.toContain(setup.token);
  expect(refresh).not.toHaveBeenCalled();
  fill('Six-digit code', '123456');
  click('Verify and sign in');
  await waitFor(() => expect(refresh).toHaveBeenCalledOnce());
  expect(request.mock.calls[1][0]).toBe('/api/v1/auth/setup');
  expect(JSON.parse(String(request.mock.calls[1][1]?.body))).toEqual({
    email: 'alice@example.test', token: setup.token, password, code: '123456'
  });
});
