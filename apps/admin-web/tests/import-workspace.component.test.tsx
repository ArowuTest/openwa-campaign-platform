import { Blob, File } from 'node:buffer';
import { webcrypto } from 'node:crypto';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { AudienceImportWorkspace } from '../app/audiences/imports/import-workspace';
import { envelope, mockHTTP } from './audience-component-test-helpers';

const auth = vi.hoisted(() => ({ session: { id: 'maker', sessionId: 'session', permissions: ['audience.read', 'audience.write'] } }));
vi.mock('../components/auth-provider', () => ({ useAuth: () => auth }));
afterEach(() => { cleanup(); vi.useRealTimers(); localStorage.clear(); vi.unstubAllGlobals(); });

async function openWorkspace(id: string, permissions: string[], wording = 'QA-v1') {
  auth.session = { id, sessionId: 'session-' + id, permissions };
  const batch = { id: 'batch', organisationId: 'org', status: 'PREVIEW_READY', uploadSessionId: 'upload', uploadedBy: 'maker',
    version: 4, sourceName: 'QA', originalFilename: 'qa.csv', byteSize: 80, updatedAt: '2026-12-29T10:00:00Z',
    uploadedRows: 34, validRows: 32, invalidRows: 1, duplicateRows: 1, malwareStatus: 'CLEAN' };
  let continued = false;
  const calls = mockHTTP((path) => {
    if (path.startsWith('/v1/organisations?')) return envelope([{ id: 'org', legalName: 'Example Org', status: 'ACTIVE' }]);
    if (path.startsWith('/v1/consent-reviews?')) return envelope([{ id: 'review', organisationId: 'org',
      status: 'APPROVED', name: 'QA consent', wordingVersion: 'QA-v1', expiresAt: '2099-01-01T00:00:00Z' }]);
    if (path.startsWith('/v1/consent-purposes?')) return envelope([{ id: 'purpose', organisationId: 'org',
      consentReviewId: 'review', active: true, code: 'QA_PROMO', name: 'Promotions', channel: 'WHATSAPP', wordingVersion: wording }]);
    if (path.startsWith('/v1/audience-imports?')) return envelope([batch]);
    if (path === '/v1/audience-imports/batch/continue') continued = true;
    if (path === '/v1/audience-imports/batch') return continued
      ? { ...batch, status: 'COMPLETED_WITH_EXCEPTIONS', insertedContacts: 32, updatedContacts: 0, version: 7 }
      : batch;
    if (path === '/v1/audience-imports/batch/reconciliation') return {
      importId: 'batch', readyForClosure: true, validationAccounted: 34, insertedContacts: 32,
      updatedContacts: 0, conflicts: { pending: 0 }, warnings: []
    };
    if (path === '/v1/audience-import-upload-sessions') throw new Error('Stop at the upload boundary');
    if (path === '/v1/audience-imports/batch/approve' || path === '/v1/audience-imports/batch/continue') return { ...batch, status: 'APPROVED', version: 5 };
    throw new Error('Unexpected route ' + path);
  });
  render(<AudienceImportWorkspace />);
  await screen.findByText('Example Org');
  fireEvent.change(screen.getByLabelText(/^Organisation/), { target: { value: 'org' } });
  return calls;
}

test.each(['QA-v1', 'other'])('upload enforces the approved wording against purpose %s', async (wording) => {
  vi.stubGlobal('Blob', Blob);
  vi.stubGlobal('crypto', webcrypto);
  const calls = await openWorkspace('maker', ['audience.read', 'audience.write'], wording);
  await screen.findByText('QA consent');
  fireEvent.change(screen.getByLabelText(/^Approved consent review/), { target: { value: 'review' } });
  await screen.findByText(/QA_PROMO/);
  fireEvent.change(screen.getByLabelText(/^Consent purpose/), { target: { value: 'purpose' } });
  fireEvent.change(screen.getByLabelText('Source name'), { target: { value: 'QA upload' } });
  fireEvent.change(screen.getByLabelText(/Audience source file/), { target: { files: [new File(['mobile,country\ninvalid,NG\n'], 'qa.csv')] } });
  await screen.findByText('Column mapping');
  const start = screen.getByRole('button', { name: 'Start resumable upload' }) as HTMLButtonElement;
  expect(start.disabled).toBe(wording !== 'QA-v1');
  fireEvent.click(start);
  const post = () => calls.find(c => c.path === '/v1/audience-import-upload-sessions');
  if (wording === 'QA-v1') {
    await waitFor(() => expect(post()).toBeTruthy());
    expect(JSON.parse(String(post()?.init.body))).toMatchObject({
      organisationId: 'org', consentReviewId: 'review', purposeId: 'purpose', wordingVersion: 'QA-v1',
      templateVersion: 'v1', mapping: { msisdn: 'mobile', country: 'country' }
    });
    await screen.findByText(/Stop at the upload boundary/);
  } else {
    expect(post()).toBeUndefined();
    expect(screen.getByRole('alert').textContent).toContain('does not match');
  }
});

test.each([
  { id: 'maker', permissions: ['*'], allow: false },
  { id: 'reader', permissions: ['audience.read'], allow: false },
  { id: 'checker', permissions: ['audience.read', 'audience.approve'], allow: true }
])('approval controls are scoped to the independent checker ($id)', async ({ id, permissions, allow }) => {
  const calls = await openWorkspace(id, permissions);
  fireEvent.click(await screen.findByRole('button', { name: 'Open' }));
  await screen.findByText('Validation review');
  await screen.findByText(/Validation complete. Review/);
  const approve = screen.queryByRole('button', { name: 'Approve import and start merge' });
  expect(Boolean(approve)).toBe(allow);
  if (id !== 'maker') expect(screen.queryByText('Start resumable upload')).toBeNull();
  if (id === 'reader') {
    fireEvent.change(screen.getByLabelText(/^Organisation/), { target: { value: '' } });
    expect(screen.queryByText('Validation review')).toBeNull();
  }
  if (approve) {
    fireEvent.click(approve);
    await screen.findByText(/Import approved/);
    expect(calls.filter(c => c.path.endsWith('/approve'))).toHaveLength(1);
  }
});

test('uploader continues a scanned upload without requesting a separate approval', async () => {
  const calls = await openWorkspace('maker', ['audience.read', 'audience.write']);
  fireEvent.click(await screen.findByRole('button', { name: 'Open' }));
  const start = await screen.findByRole('button', { name: 'Continue with 32 valid rows' });
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  fireEvent.click(start);
  await screen.findByText(/Preparing contacts/);
  expect(calls.filter(c => c.path.endsWith('/continue'))).toHaveLength(1);
  expect(calls.some(c => c.path.endsWith('/approve'))).toBe(false);
  await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
  expect(screen.getByText(/Import complete with exceptions. 32 inserted, 0 updated/)).toBeDefined();
  expect(screen.queryByText(/Preparing contacts/)).toBeNull();
  expect(screen.queryByText(/preview ready/i)).toBeNull();
  expect(screen.getByRole('button', { name: 'Use entire upload' })).toBeDefined();
});
