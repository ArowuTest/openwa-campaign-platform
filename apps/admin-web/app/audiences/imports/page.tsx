import { PageHeader } from '../../../components/page-header';
import { AudienceImportWorkspace } from './import-workspace';

export default function AudienceImportsPage() {
  return (
    <>
      <PageHeader
        title="Audience imports"
        description="Upload a list, review the results and prepare valid contacts for a campaign."
      />
      <AudienceImportWorkspace />
    </>
  );
}
