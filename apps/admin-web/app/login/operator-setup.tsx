'use client';

import { FormEvent, useEffect, useState } from 'react';
import { QRCodeSVG } from 'qrcode.react';
import { APIError, apiRequest } from '../../lib/api';

export type Setup = { token: string; secret: string; expiresAt: string };

export function authenticatorUri(email: string, secret: string) {
  const issuer = 'Campaign Ops';
  const label = encodeURIComponent(issuer) + ':' + encodeURIComponent(email);
  const query = new URLSearchParams({ secret, issuer, digits: '6', period: '30' });
  return 'otpauth://totp/' + label + '?' + query.toString().replace(/\+/g, '%20');
}

export function OperatorSetup({ email, setup, cancel, complete }: {
  email: string;
  setup: Setup;
  cancel: () => void;
  complete: () => Promise<void>;
}) {
  const [password, setPassword] = useState('');
  const [repeat, setRepeat] = useState('');
  const [code, setCode] = useState('');
  const [scan, setScan] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useEffect(() => {
    const timer = window.setTimeout(cancel, Math.max(0, Date.parse(setup.expiresAt) - Date.now()));
    return () => window.clearTimeout(timer);
  }, [setup, cancel]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy) return;
    setError('');
    if (!scan) {
      if (Array.from(password.trim()).length < 20) return setError('Choose at least 20 characters.');
      if (password !== repeat) return setError('The passwords do not match.');
      setScan(true);
      return;
    }
    setBusy(true);
    try {
      await apiRequest('/v1/auth/setup', {
        method: 'POST', body: JSON.stringify({ email, token: setup.token, password, code })
      });
    } catch (cause) {
      setBusy(false);
      setCode('');
      if (cause instanceof APIError && cause.code === 'PASSWORD_POLICY') setScan(false);
      setError(cause instanceof Error ? cause.message : 'Setup failed. Sign in again.');
      return;
    }
    setPassword('');
    setRepeat('');
    try { await complete(); } catch { cancel(); }
  }

  const uri = scan ? authenticatorUri(email, setup.secret) : '';
  return (
    <section className="auth-card" aria-labelledby="setup-title">
      <div className="auth-heading">
        <span className="eyebrow">Account setup &middot; Step {scan ? 2 : 1} of 2</span>
        <h1 id="setup-title">{scan ? 'Set up your authenticator' : 'Choose your password'}</h1>
        <p style={{ overflowWrap: 'anywhere' }}>{email}</p>
      </div>
      {error && <div role="alert" className="alert alert-danger">{error}</div>}
      <form onSubmit={submit} className="form-stack">
        {scan ? <>
          <p>Scan this code in your authenticator app. Keep the setup key private.</p>
          <QRCodeSVG value={uri} size={196} marginSize={4} title="Authenticator setup QR code" style={{ maxWidth: '100%', height: 'auto', justifySelf: 'center' }} />
          <details><summary>Enter the key manually</summary><code style={{ overflowWrap: 'anywhere' }}>{setup.secret}</code></details>
          <label>Six-digit code<input required inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" maxLength={6} value={code} onChange={e => setCode(e.target.value)} /></label>
        </> : <>
          <p>Use at least 20 characters and choose a password different from your temporary one.</p>
          <label>New password<input required type="password" autoComplete="new-password" minLength={20} value={password} onChange={e => setPassword(e.target.value)} /></label>
          <label>Confirm password<input required type="password" autoComplete="new-password" value={repeat} onChange={e => setRepeat(e.target.value)} /></label>
        </>}
        <button className="primary auth-submit" type="submit" disabled={busy}>{busy ? 'Verifying...' : scan ? 'Verify and sign in' : 'Continue to authenticator'}</button>
        <button type="button" disabled={busy} onClick={cancel}>Cancel and return to sign in</button>
      </form>
      <p className="auth-footnote">Finish by {new Date(setup.expiresAt).toLocaleTimeString()}. Signing in again replaces this setup code.</p>
    </section>
  );
}
