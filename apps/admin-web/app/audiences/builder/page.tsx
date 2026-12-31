import { FilterBuilder } from '../../../components/filter-builder';

export default async function AudienceBuilderPage({ searchParams }: {
  searchParams: Promise<{ upload?: string | string[]; segment?: string | string[]; cohort?: string | string[] }>;
}) {
  const { upload, segment, cohort } = await searchParams;
  if (upload !== undefined || segment !== undefined || cohort !== undefined) {
    const id = /^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/i;
    const group = cohort === undefined ? '1/1' : cohort;
    const parts = typeof group === 'string' && /^([1-9][0-9]?)\/([1-9][0-9]?)$/.exec(group);
    if (typeof group !== 'string' || !parts || Number(parts[1]) > Number(parts[2]) || Number(parts[2]) > 32 ||
        typeof upload !== 'string' || typeof segment !== 'string' || !id.test(upload) || !id.test(segment))
      return <p role="alert">Invalid upload link. Reopen the completed upload.</p>;
    return <><h1>Check eligible recipients</h1>
      <FilterBuilder key={upload + segment + group} cohort={group} uploadId={upload} segmentId={segment} /></>;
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
