package store

import (
	"regexp"
	"strings"
	"testing"
)

func TestEveryMigrationHasAMatchingUpAndDownFile(t *testing.T) {
	files, err := sqlFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`^(\d{6}_[a-z0-9_]+)\.(up|down)\.sql$`)
	up, down := map[string]bool{}, map[string]bool{}
	for _, file := range files {
		m := name.FindStringSubmatch(file.Name())
		if m == nil {
			t.Errorf("%q does not look like 000001_name.up.sql or 000001_name.down.sql", file.Name())
			continue
		}
		if m[2] == "up" {
			up[m[1]] = true
		} else {
			down[m[1]] = true
		}
	}
	if len(up) == 0 {
		t.Fatal("no migrations are embedded")
	}
	for version := range up {
		if !down[version] {
			t.Errorf("%s has no .down.sql", version)
		}
	}
	for version := range down {
		if !up[version] {
			t.Errorf("%s has a .down.sql but no .up.sql", version)
		}
	}
}

func TestSeedAndResetSQLAreEmbeddedAndResetKeepsTheMigrationHistory(t *testing.T) {
	if !strings.Contains(seedSQL(), "INSERT INTO reviews") {
		t.Error("seed.sql does not insert reviews")
	}
	if !strings.Contains(strings.ToUpper(resetSQL()), "TRUNCATE") {
		t.Error("reset.sql does not truncate anything")
	}
	// Truncating schema_migrations would make the next migrate try to create tables that already exist.
	if regexp.MustCompile(`(?is)truncate[^;]*schema_migrations`).MatchString(resetSQL()) {
		t.Error("reset.sql truncates schema_migrations")
	}
}
