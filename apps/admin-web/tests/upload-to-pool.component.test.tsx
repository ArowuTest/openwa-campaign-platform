import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import AudienceBuilderPage from '../app/audiences/builder/page';
import { ImportCohorts } from '../app/audiences/imports/import-cohorts';
import { DeliveryMonitor, FrozenAudiencePicker } from '../app/campaigns/[id]/sending-controls';
import { envelope, mockHTTP } from './audience-component-test-helpers';

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const source = { id: 'aaaaaaaa-0000-4000-8000-000000000001', organisationId: 'org-a', sourceName: 'November list' };

test('resumes a partial split, reuses the exact saved group and rejects a different split', async () => {
  const inventory: object[] = [];
  let attempts = 0;
  mockHTTP((path, init) => {
    if (path.startsWith('/v1/segments?organisationId=org-a')) return envelope(inventory);
    if (path === '/v1/segments' && init.method === 'POST') {
      attempts++;
      if (attempts === 2) throw new Error('interrupted');
      const body = JSON.parse(String(init.body));
      const segment = { ...body, id: 'segment-' + attempts, status: 'ACTIVE' };
      inventory.push(segment);
      return segment;
    }
    throw new Error('Unexpected request ' + path);
  });
  render(<ImportCohorts source={source} />);
  const count = screen.getByLabelText('Number of groups');
  const prepare = screen.getByRole('button', { name: 'Prepare groups' });
  fireEvent.change(count, { target: { value: '2' } });
  fireEvent.click(prepare);
  await screen.findByText(/Confirmed 1 of 2/);
  expect(screen.queryByRole('link', { name: /Check eligible/ })).toBeNull();
  fireEvent.click(prepare);
  await screen.findByText(/All 2 groups are saved/);
  for (const [part, id] of [[1, 'segment-1'], [2, 'segment-3']] as const) {
    const link = screen.getByRole('link', { name: 'Check eligible recipients for group ' + part + ' of 2' });
    expect(link.getAttribute('href')).toBe('/audiences/builder?upload=' + source.id + '&segment=' + id + '&cohort=' + part + '%2F2');
  }
  expect(attempts).toBe(3);
  expect(inventory).toEqual([1,2].map(i => expect.objectContaining({organisationId:'org-a',definition:{
    join:'AND',rules:[{definitionCode:'IMPORT_COHORT',operator:'equals',values:[source.id + '/' + i + '/2']}]
  }})));
  fireEvent.change(count, { target: { value: '3' } });
  fireEvent.click(prepare);
  await screen.findByText(/different split/);
  expect(attempts).toBe(3);
});

test('only a completed snapshot from this campaign can advance to validation', async () => {
  mockHTTP(() => envelope([
    {campaignId:'a',snapshotId:'right',status:'COMPLETED',processedCount:8},
    {campaignId:'b',snapshotId:'wrong',status:'COMPLETED',processedCount:5},
    {campaignId:'a',snapshotId:'pending',status:'RUNNING',processedCount:1}
  ]));
  const validate = vi.fn(async () => {});
  render(<FrozenAudiencePicker campaignId="a" maximum={10} busy={false} validate={validate}/>);
  await screen.findByRole('option', {name:/right/});
  expect(screen.queryByRole('option',{name:/wrong|pending/})).toBeNull();
  fireEvent.change(screen.getByLabelText('Completed campaign snapshot'),{target:{value:'right'}});
  fireEvent.click(screen.getByRole('button',{name:'Validate selected audience'}));
  expect(validate).toHaveBeenCalledWith('right');
});

test('monitor refreshes only its campaign and distinguishes failed reads from zero delivery', async () => {
  let fails = false;
  mockHTTP(path => {
    if (path !== '/v1/campaigns/a/metrics' || fails) throw new Error('Unavailable');
    return {sentTotal:7,deliveredTotal:0};
  });
  render(<DeliveryMonitor campaignId="a" pool="pool-a" status="COMPLETED"/>);
  const refresh = screen.getByRole('button',{name:'Refresh delivery counts'});
  fireEvent.click(refresh);
  await screen.findByText('7');
  expect(within(screen.getByText('Delivered').parentElement!).getByText('0')).toBeTruthy();
  fails = true;
  fireEvent.click(refresh);
  await waitFor(() => expect(screen.queryByText('7')).toBeNull());
  expect(within(screen.getByText('Delivered').parentElement!).getByText('Unavailable')).toBeTruthy();
});

test.each([
  { cohort: '1/1', edited: false }, { cohort: '1/1', edited: true },
  { cohort: '2/2', edited: false }, { cohort: '2/2', edited: true }
])('builder checks saved group $cohort for changes (edited=$edited)', async ({ cohort, edited }) => {
  const id = 'bbbbbbbb-0000-4000-8000-000000000002';
  const definition = { join: 'AND', rules: [{ definitionCode: 'IMPORT_COHORT', operator: 'equals', values: [source.id + '/' + cohort] }] };
  const group = { id, organisationId: source.organisationId, name: source.sourceName + ' \u00b7 ' + source.id + ' \u00b7 group ' + cohort[0], status: 'ACTIVE', definition, version: 1 };
  const writes: string[] = [];
  mockHTTP((path, init) => {
    if (init.method === 'POST') writes.push(path);
    if (path.startsWith('/v1/segments?')) return envelope([group]);
    if (path === '/v1/segments/' + id) return edited ? { ...group, definition: { ...definition,
      rules: [{ ...definition.rules[0], values: [source.id + '/1/2'] }] } } : group;
    if (path === '/v1/audience-imports/' + source.id) return { ...source, purposeId: 'p', status: 'COMPLETED_WITH_EXCEPTIONS' };
    if (path === '/v1/filter-definitions') return envelope([{ code: 'IMPORT_COHORT', displayName: 'Upload cohort', dataType: 'text', operators: ['equals'], allowedValues: [] }]);
    if (path.startsWith('/v1/organisations?')) return envelope([{ id: 'org-a', legalName: 'Example', status: 'ACTIVE' }]);
    if (path.startsWith('/v1/consent-purposes?')) return envelope([{ id: 'p', organisationId: 'org-a', name: 'Promotion', code: 'PROMO', active: true, channel: 'WHATSAPP' }]);
    return envelope([]);
  });
  if (cohort === '1/1') {
    const view = render(<ImportCohorts source={source} />);
    fireEvent.click(screen.getByRole('button', { name: 'Use entire upload' }));
    const link = await screen.findByRole('link', { name: 'Check eligible recipients' });
    expect(link.getAttribute('href')).toBe('/audiences/builder?upload=' + source.id + '&segment=' + id);
    view.unmount();
  }
  render(await AudienceBuilderPage({ searchParams: Promise.resolve({ upload: source.id, segment: id, cohort: cohort === '1/1' ? undefined : cohort }) }));
  if (edited) {
    await screen.findByText(/no longer matches/);
    expect(screen.queryByLabelText('Organisation')).toBeNull();
  } else {
    await screen.findByRole('option', { name: /PROMO/ });
    expect((screen.getByLabelText('Organisation') as HTMLSelectElement).value).toBe('org-a');
    expect((screen.getByLabelText('Consent purpose') as HTMLSelectElement).value).toBe('p');
    expect((screen.getByLabelText('Segment name') as HTMLInputElement).value).toBe(group.name);
    expect(screen.getByDisplayValue(source.id + '/' + cohort)).toBeTruthy();
  }
  expect(writes).toEqual([]);
});

test.each(['0/2', '3/2', '1/33', '1/02', '1/2/3'])('invalid split %s cannot open the builder', async cohort => {
  render(await AudienceBuilderPage({ searchParams: Promise.resolve({
    upload: source.id, segment: 'bbbbbbbb-0000-4000-8000-000000000002', cohort
  }) }));
  expect(screen.getByRole('alert').textContent).toContain('Invalid upload link');
});
