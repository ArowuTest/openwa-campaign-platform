import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import LoginPage from '../app/login/page';

vi.mock('next/navigation', () => ({ useRouter: () => ({ push: vi.fn() }) }));
vi.mock('../components/auth-provider', () => ({ useAuth: () => ({ status: 'anonymous' }) }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

test('revealing a password preserves its exact value and submitting masks it again', async () => {
  const request = vi.fn<typeof fetch>(async () =>
    new Response(JSON.stringify({ error: 'AUTHENTICATION_FAILED' }), {
      status: 401, headers: { 'content-type': 'application/json' }
    }));
  vi.stubGlobal('fetch', request);
  render(<LoginPage />);
  fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'operator@example.test' } });
  const field = screen.getByLabelText('Password');
  const password = ' space + mixed CASE ! ';
  expect(field.getAttribute('type')).toBe('password');
  fireEvent.change(field, { target: { value: password } });
  fireEvent.click(screen.getByLabelText('Show password'));
  expect(field.getAttribute('type')).toBe('text');
  fireEvent.click(screen.getByRole('button', { name: 'Continue securely' }));
  expect(field.getAttribute('type')).toBe('password');
  expect((await screen.findByRole('alert')).textContent).toContain('could not be verified');
  expect(JSON.parse(String(request.mock.calls[0][1]?.body)).password).toBe(password);
  expect(screen.getByText('Forgot your password?')).toBeTruthy();
});
