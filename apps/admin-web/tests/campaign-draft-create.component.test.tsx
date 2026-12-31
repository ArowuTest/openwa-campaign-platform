import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { CampaignManager } from '../app/campaigns/campaign-manager';
const permissions = vi.hoisted(() => ['campaign.read', 'campaign.write']);
vi.mock('../components/auth-provider', () => ({ useAuth: () => ({ session: { id: 'operator', sessionId: 'session', permissions } }) }));
afterEach(()=>{permissions.splice(0, permissions.length, 'campaign.read', 'campaign.write');cleanup();vi.unstubAllGlobals();});
function inventory(path: string) {
 const items = path.includes('/organisations?') ? [{ id: 'org', name: 'Example', legalName: 'Example', status: 'ACTIVE' }] :
 path.includes('/campaign-options/sender-pools?') ? [{id:'pool', name:'Sender', organisationId:'org', status:'ACTIVE'}] :
 path.includes('/campaign-options/gateway-pools?') ? [{id:'gateway', name:'Gateway', engine:'WHATSAPP_WEB_JS', adapterVersion:'v1', status:'ACTIVE'}] :
 path.includes('/consent-reviews?') ? [{id:'review', organisationId:'org', name:'Review', status:'APPROVED'}] :
 path.includes('/consent-purposes?') ? [{id:'purpose', organisationId:'org', consentReviewId:'review', code:'PROMO', name:'Promo', active:true, channel:'WHATSAPP'}] : [];
 return { items, count:items.length, hasMore:false };
}

async function fillDraft() {
 for(const [label,value] of [['Organisation ID','org'],['Approved consent-review ID','review'],['Consent purpose ID','purpose'],['Gateway pool ID','gateway'],['Sender pool ID','pool']]){
  const select = screen.getByLabelText(label);
  await waitFor(()=>expect(select.querySelector('option[value="'+value+'"]')).toBeTruthy());
  fireEvent.change(select,{target:{value}});
 }
 for(const [label,value] of [['Campaign name','Created'],['Maximum unique recipients','10'],['Routing policy version','r1'],['Capacity evidence version','c1']])
  fireEvent.change(screen.getByLabelText(label),{target:{value}});
}

test('create permits incomplete schedule and exposes the returned campaign link beyond the inventory page',async()=>{
 const calls:Array<{path:string;init:RequestInit}>=[];
 vi.stubGlobal('fetch',async(input:RequestInfo|URL,init:RequestInit={})=>{
  const path=String(input);calls.push({path,init});
  return new Response(JSON.stringify(init.method==='POST'?{id:'returned-campaign',name:'Created',status:'DRAFT'}:inventory(path)),{status:200,headers:{'content-type':'application/json'}});
 });
 render(<CampaignManager/>);
 await screen.findByRole('heading',{name:'Create draft campaign'});
 expect(screen.getByLabelText('Requested start (UTC)')).toHaveProperty('required',false);
 expect(screen.getByLabelText('Completion deadline (UTC)')).toHaveProperty('required',false);
 await fillDraft();
 fireEvent.submit(screen.getByRole('button',{name:'Create governed draft'}).closest('form')!);
 const link=await screen.findByRole('link',{name:'Open created draft'});
 expect(link.getAttribute('href')).toBe('/campaigns/returned-campaign');
 await waitFor(()=>expect(calls.filter(c=>c.init.method==='POST')).toHaveLength(1));
 const payload=JSON.parse(String(calls.find(c=>c.init.method==='POST')?.init.body));
 expect(payload.transport).toMatchObject({senderPoolId:'pool',gatewayPoolId:'gateway',adapterVersion:'v1'});
 expect(calls.some(c=>c.path.includes('/admin/'))).toBe(false);
 expect(payload.requestedStartAt).toBeUndefined();expect(payload.completionDeadlineAt).toBeUndefined();
});

test('creation schedule fields explicitly use UTC instants independently of declared timezone',async()=>{
 const calls:Array<{init:RequestInit}>=[];
 vi.stubGlobal('fetch',async(_input:RequestInfo|URL,init:RequestInit={})=>{calls.push({init});return new Response(JSON.stringify(init.method==='POST'?{id:'created-utc',name:'Created',status:'DRAFT'}:inventory(String(_input))),{status:200,headers:{'content-type':'application/json'}});});
 render(<CampaignManager/>);
 await fillDraft();
 fireEvent.change(screen.getByLabelText('Requested start (UTC)'),{target:{value:'2026-10-10T12:34'}});
 fireEvent.change(screen.getByLabelText('Campaign timezone'),{target:{value:'Africa/Lagos'}});
 fireEvent.submit(screen.getByRole('button',{name:'Create governed draft'}).closest('form')!);
 await screen.findByRole('link',{name:'Open created draft'});
 const body=JSON.parse(String(calls.find(c=>c.init.method==='POST')?.init.body));
 expect(body.requestedStartAt).toBe('2026-10-10T12:34:00.000Z');expect(body.timezone).toBe('Africa/Lagos');expect(body.completionDeadlineAt).toBeUndefined();
});

test.each([true, false])('campaign register survives unavailable sender inventory (permission=%s)', async (allowed) => {
  if (!allowed) permissions.pop();
  const paths: string[] = [];
  vi.stubGlobal('fetch', async (input: RequestInfo | URL) => {
    const path = String(input);
    paths.push(path);
    const ok = path.includes('/campaigns?');
    return Response.json(ok ? { items: [{ id: 'existing', name: 'Existing draft', status: 'DRAFT', maximumUniqueRecipients: 2, eligibleAudienceCount: 0 }] } : {}, { status: ok ? 200 : 403 });
  });
  render(<CampaignManager />);
  await screen.findByText('Existing draft');
  if (allowed) await screen.findByText(/Could not load organisations/);
  expect(screen.queryByText('Create governed draft')).toBeNull();
  expect(paths.some(path => path.includes('sender-pools'))).toBe(allowed);
});
