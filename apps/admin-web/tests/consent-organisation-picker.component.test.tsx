import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';
import { ConsentReviewManager } from '../app/consent-reviews/review-manager';

const auth = vi.hoisted(() => ({session:{id:'maker',sessionId:'qa-session',permissions:['*']}}));
vi.mock('../components/auth-provider',()=>({useAuth:()=>auth}));
afterEach(()=>{ cleanup(); vi.unstubAllGlobals(); });
const response = (data:unknown,status=200)=>new Response(JSON.stringify(data),{status,headers:{'content-type':'application/json'}});
const orgA = {id:'00000000-0000-4000-8000-000000000001',legalName:'Alpha Active',status:'ACTIVE'};
const orgB = {id:'00000000-0000-4000-8000-000000000002',legalName:'Beta Active',tradingName:'Beta Trading',status:'ACTIVE'};
const inactive = {id:'00000000-0000-4000-8000-000000000003',legalName:'Inactive Client',status:'UNDER_REVIEW'};

test('authorised maker selects a named active organisation across pages; only its UUID is posted',async()=>{
  let payload:Record<string,unknown>|undefined;
  vi.stubGlobal('fetch',async(input:RequestInfo|URL,init:RequestInit={})=>{
    const path=String(input).replace('/api','');
    if(path==='/v1/organisations?limit=100') return response({items:[orgA,inactive],count:2,hasMore:true,nextCursor:'next'});
    if(path==='/v1/organisations?limit=100&cursor=next') return response({items:[orgB],count:1,hasMore:false});
    if(path.startsWith('/v1/consent-reviews?')) return response({items:[],count:0,hasMore:false});
    if(path==='/v1/consent-reviews'&&init.method==='POST'){
      payload=JSON.parse(String(init.body));
      return response({error:'CONSENT_REVIEW_INVALID',details:{fields:{name:'Review name required'}}},422);
    }
    throw new Error('Unexpected path '+path);
  });
  render(<ConsentReviewManager/>);
  await screen.findByRole('option',{name:/Beta Trading/});
  expect(screen.queryByRole('option',{name:/Inactive Client/})).toBeNull();
  const selector=screen.getByLabelText('Organisation');
  fireEvent.change(selector,{target:{value:orgB.id}});
  fireEvent.submit(screen.getByRole('button',{name:'Create draft review'}).closest('form')!);
  await waitFor(()=>expect(payload?.organisationId).toBe(orgB.id));
  expect(payload).not.toHaveProperty('organisationName');
  await screen.findByText('Review name required');
  expect((selector as HTMLSelectElement).value).toBe(orgB.id);
});

test('failed organisation inventory is visible and recoverable, with no unverified selection',async()=>{
 let attempts=0;
 vi.stubGlobal('fetch',async(input:RequestInfo|URL)=>{
   const path=String(input).replace('/api','');
   if(path==='/v1/organisations?limit=100'){
     attempts++;
     return attempts===1 ? response({error:'INTERNAL_ERROR',message:'private diagnostic'},500): response({items:[orgA],count:1,hasMore:false});
   }
   if(path.startsWith('/v1/consent-reviews?')) return response({items:[],count:0,hasMore:false});
   throw new Error('Unexpected path '+path);
 });
 render(<ConsentReviewManager/>);
 await screen.findByText(/Unable to load active organisations/);
 expect(screen.queryByText('private diagnostic')).toBeNull();
 expect((screen.getByLabelText('Organisation') as HTMLSelectElement).disabled).toBe(true);
 fireEvent.click(screen.getByRole('button',{name:'Retry organisations'}));
 await screen.findByRole('option',{name:'Alpha Active'});
 expect((screen.getByLabelText('Organisation') as HTMLSelectElement).disabled).toBe(false);
});
