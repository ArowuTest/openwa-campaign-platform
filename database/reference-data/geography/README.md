# Geography reference data

The hierarchy is configurable by country:

- level 1: state, province or region
- level 2: LGA, district, county or local authority
- optional deeper levels may be introduced without changing contact records

Production imports must include source, effective date and version. Nigeria must include all states and LGAs before real audience data is loaded.

## Loading the Nigerian reference tables

On a fresh database run `001_nigeria_core.sql` followed by `002_nigeria_lgas.sql` with stop-on-error enabled. The migration chain alone leaves the country table empty. Even phone-only uploads require an active country for the selected default. Use the core seed only for initial setup because it can reactivate existing entries.

The second script checks 37 parent areas including the FCT and 774 LGAs. It preserves existing IDs, refuses incomplete coverage and rolls back on conflicting geography. Match an LGA within its parent state. An LGA name alone can be ambiguous.

### Data provenance

OpenWA reference version 2026-12-31 uses [Nigeria COD-AB v01](https://data.humdata.org/dataset/cod-ab-nga), published by OCHA Nigeria from OSGOF, Ehealth and the UN Cartographic Section under CC BY-IGO. The source was valid for humanitarian use from 17 April 2019 and reviewed on 30 October 2025. The workbook resource is `3da76c47-38dd-4888-93bf-d84e57a3129e`, SHA-256 `351abf10f64b0c868efd85ba7f9d913895ab06246ae36f63d7e77105eec5cc44`.

The import uses the admin-2 names and parent relationships. Existing Lagos codes remain unchanged. OpenWA retains Ibeju-Lekki and Ifako-Ijaiye for the source names Ibeju/Lekki and Ifako-Ijaye. Other LGAs use the source P-code. This is a reference list for matching upload records. It does not infer anyone's location from a phone number.
