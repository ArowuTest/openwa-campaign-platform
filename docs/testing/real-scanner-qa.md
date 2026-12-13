# Isolated ClamAV upload finalisation QA

This optional integration check uses the real ClamAV daemon, the application INSTREAM adapter, the actual PostgreSQL upload finalisation repository, and the restricted `campaign_audience_worker` database role. It deliberately uses a harmless custom signature, not a production virus database. It is **not** production malware detection certification.

Prerequisites:

- Dedicated PostgreSQL test database `openwa_upload_finaliser_role_review_20261007`, with the current migrations, bootstrap roles, and reference data applied. Never use a live database.
- An isolated real ClamAV daemon bound only to `127.0.0.1:55896`. Do not connect production services, recipients or objects.
- In the daemon's isolated signature directory, create a test hash signature for the exact harmless CSV bytes:

```sh
printf 'msisdn,country\nOPENWA_QA_SIGNATURE_MARKER_20261213,NG\n' > marked.csv
printf '%s:%s:OpenWA.QA.CSV.Marker\n' "$(md5sum marked.csv | cut -d' ' -f1)" "$(wc -c < marked.csv | tr -d ' ')" > qa.hdb
```

Load or reload the signature database and verify the daemon is listening before running the test. MD5 here is the ClamAV hash-signature file format only, not the application's SHA-256 upload integrity contract.

```sh
export POSTGRES_UPLOAD_FINALISER_ROLE_DATABASE_URL='postgres://postgres@127.0.0.1:55893/openwa_upload_finaliser_role_review_20261007?sslmode=disable'
export OPENWA_QA_CLAMAV_ADDRESS=127.0.0.1:55896
go test -count=1 -v ./internal/audience/importer -run '^TestPostgreSQLUploadFinaliserRealClamAV$'
```

The clean synthetic CSV must produce exactly one import in VALIDATING with clean scan state. The matching harmless fixture must produce a FAILED upload session, an actionable signature failure and no linked or persisted import. Neither test sends messages. The database is a disposable fixture, not the browser UAT database. Stop the dedicated scanner after the check. Full current official signatures, real worker runtime, authenticated upload UI acceptance, scanner availability and production assurance remain separate gates.
