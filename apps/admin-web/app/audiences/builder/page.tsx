import { FilterBuilder } from '../../../components/filter-builder';

export default async function AudienceBuilderPage({ searchParams }: {
  searchParams: Promise<{ upload?: string | string[]; segment?: string | string[] }>;
}) {
  const { upload, segment } = await searchParams;
  if (upload !== undefined || segment !== undefined) {
    const id = /^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/i;
    if (typeof upload !== 'string' || typeof segment !== 'string' || !id.test(upload) || !id.test(segment))
      return <p role="alert">Invalid upload link. Reopen the completed upload.</p>;
    return <><h1>Check eligible recipients</h1>
      <FilterBuilder key={upload + segment} uploadId={upload} segmentId={segment} /></>;
  }
  return (
    <>
      <div className="toolbar">
        <div>
          <h1>Audience builder</h1>
          <p className="muted">Build, validate, estimate and save reusable segments using the current governed filter registry.</p>
        </div>
      </div>
      <FilterBuilder />
    </>
  );
}
