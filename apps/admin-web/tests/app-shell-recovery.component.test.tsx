import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import type { ComponentPropsWithoutRef } from 'react';
import { AppShell } from '../components/app-shell';
import type { SessionContext } from '../lib/session';

const state = vi.hoisted(() => ({
  path: '/campaigns',
  status: 'anonymous' as 'anonymous' | 'authenticated',
  session: undefined as SessionContext | undefined,
  replace: vi.fn(),
  logout: vi.fn()
}));

vi.mock('next/navigation', () => ({
  usePathname: () => state.path,
  useRouter: () => ({ replace: state.replace })
}));
vi.mock('next/link', () => ({
  default: (props: ComponentPropsWithoutRef<'a'>) => <a {...props} />
}));
vi.mock('../components/auth-provider', () => ({
  useAuth: () => ({ status: state.status, session: state.session, logout: state.logout })
}));

beforeEach(() => {
  state.path = '/campaigns';
  state.status = 'anonymous';
  state.session = undefined;
  state.replace.mockClear();
});
afterEach(cleanup);

test.each(['/campaigns', '/step-up', '/access-denied'])(
  'anonymous navigation to %s redirects to login without mounting protected content',
  async (path) => {
    state.path = path;
    render(<AppShell><p>Protected child content</p></AppShell>);
    await waitFor(() => expect(state.replace).toHaveBeenCalledWith('/login?returnTo=' + encodeURIComponent(path)));
    expect(screen.queryByText('Protected child content')).toBeNull();
  }
);

test.each(['/login', '/mfa'])('anonymous navigation to public %s remains available', (path) => {
  state.path = path;
  render(<AppShell><p>Public sign-in content</p></AppShell>);
  expect(screen.getByText('Public sign-in content')).toBeTruthy();
  expect(state.replace).not.toHaveBeenCalled();
});

test.each(['/step-up', '/access-denied'])('authenticated navigation to %s remains available', (path) => {
  state.path = path;
  state.status = 'authenticated';
  state.session = {
    id: 'qa-operator', sessionId: 'qa-session', email: 'qa@example.test',
    displayName: 'QA operator', permissions: ['campaign.read']
  };
  render(<AppShell><p>Authenticated recovery content</p></AppShell>);
  expect(screen.getByText('Authenticated recovery content')).toBeTruthy();
  expect(state.replace).not.toHaveBeenCalled();
});

test('authenticated user lacking the required permission still redirects to access denied', async () => {
  state.path = '/admin/users';
  state.status = 'authenticated';
  state.session = {
    id: 'qa-operator', sessionId: 'qa-session', email: 'qa@example.test',
    displayName: 'QA operator', permissions: ['campaign.read']
  };
  render(<AppShell><p>Restricted page content</p></AppShell>);
  await waitFor(() => expect(state.replace).toHaveBeenCalledWith('/access-denied?permission=identity.admin'));
});

test('sign out remains available when a different operator signs in without a reload', async () => {
  state.status = 'authenticated';
  state.session = { id: 'first', sessionId: 'one', email: 'first@example.test', displayName: 'First', permissions: ['campaign.read'] };
  state.logout.mockResolvedValueOnce(undefined);
  const view = render(<AppShell>Work</AppShell>);
  fireEvent.click(screen.getAllByRole('button', { name: 'Sign out' })[0]);
  await waitFor(() => expect(state.replace).toHaveBeenCalledWith('/login'));
  state.path = '/login';
  view.rerender(<AppShell>Login</AppShell>);
  state.session = { id: 'second', sessionId: 'two', email: 'second@example.test', displayName: 'Second', permissions: ['organisation.read'] };
  state.path = '/organisations';
  view.rerender(<AppShell>Register</AppShell>);
  const buttons = screen.getAllByRole('button', { name: 'Sign out' });
  expect(buttons).toHaveLength(2);
  for (const button of buttons) expect((button as HTMLButtonElement).disabled).toBe(false);
});
