package main

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "campaign-platform/internal/persistence/database"
)

func TestControlSchemaReadinessRequiresReviewBoundPurposes(t *testing.T) {
	pre := os.Getenv("POSTGRES_CONTROL_PRE_PURPOSE_DATABASE_URL")
	current := os.Getenv("POSTGRES_CONTROL_PURPOSE_DATABASE_URL")
	if pre == "" || current == "" {
		t.Skip("purpose schema readiness DSNs not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, dsn string
		ready     bool
	}{{"before migration", pre, false}, {"after migration", current, true}} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("postgres", tc.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err = db.PingContext(ctx); err != nil {
				t.Fatal(err)
			}
			err = verifyControlSchema(ctx, db)
			if tc.ready && err != nil {
				t.Fatalf("migrated schema rejected: %v", err)
			}
			if !tc.ready && (err == nil || err.Error() != "required database migrations are not applied") {
				t.Fatalf("unmigrated schema did not fail closed: %v", err)
			}
		})
	}
}
