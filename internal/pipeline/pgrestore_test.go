package pipeline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runPgRestore runs the composed Stage pgrestore.sh under dash (the /bin/sh of the Debian-based Postgres image) or sh, with the extract marker and the dump already in place.
// A stub psql on PATH appends each call's arguments to a log and prints nothing (so the target database does not exist); a stub sleep skips the final wait.
// It returns the combined output, the psql call log, whether .step-failed was written, and the exit error.
func runPgRestore(t *testing.T, dump string, env map[string]string) (out, psqlCalls string, failed bool, err error) {
	t.Helper()
	sh, lookErr := exec.LookPath("dash")
	if lookErr != nil {
		if sh, lookErr = exec.LookPath("sh"); lookErr != nil {
			t.Skip("no POSIX sh found")
		}
	}
	bin := t.TempDir()
	write := func(name, script string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("psql", `printf '%s\n' "$*" >> "$PSQL_LOG"`+"\n")
	write("sleep", "exit 0\n")

	root := t.TempDir()
	work := filepath.Join(root, "restore-pod")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".step-extract-done"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "dump"), []byte(dump), 0o644); err != nil {
		t.Fatal(err)
	}
	psqlLog := filepath.Join(t.TempDir(), "psql.log")

	cmd := exec.Command(sh, "-c", MustRestoreScript("pgrestore.sh"))
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"PSQL_LOG=" + psqlLog,
		"WORKDIR=" + root,
		"HOSTNAME=restore-pod",
		"PGHOST=db.example",
		"PGPORT=5432",
		"PGUSER=postgres",
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	b, err := cmd.CombinedOutput()
	calls, readErr := os.ReadFile(psqlLog)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	_, statErr := os.Stat(filepath.Join(work, ".step-failed"))
	return string(b), string(calls), statErr == nil, err
}

func TestPgRestoreRejectsUnsafeIdentifiersBeforePsql(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"database with double quote": {"PGDATABASE": `x"; DROP DATABASE y; --`},
		"database with single quote": {"PGDATABASE": `x' OR '1'='1`},
		"database as conninfo":       {"PGDATABASE": "host=evil dbname=app"},
		"owner with double quote":    {"PGDATABASE": "app_db", "PG_OWNER_ROLE": `owner"; DROP ROLE postgres; --`},
		"owner with single quote":    {"PGDATABASE": "app_db", "PG_OWNER_ROLE": "o'wner"},
		"owner with dollar quote":    {"PGDATABASE": "app_db", "PG_OWNER_ROLE": "a$$b"},
	} {
		t.Run(name, func(t *testing.T) {
			out, calls, failed, err := runPgRestore(t, "SELECT 1;\n", env)
			if err == nil {
				t.Fatalf("pgrestore.sh exited 0:\n%s", out)
			}
			if calls != "" {
				t.Errorf("psql ran before the identifier check:\n%s", calls)
			}
			if !strings.Contains(out, "ERROR: unsupported identifier") {
				t.Errorf("missing error log in:\n%s", out)
			}
			if !failed {
				t.Error("pgrestore.sh did not write .step-failed")
			}
		})
	}
}

func TestPgRestoreAcceptsPlainIdentifiersAndSkipsUnsafeDumpRoles(t *testing.T) {
	dump := strings.Join([]string{
		`ALTER TABLE "public"."t" OWNER TO "app_owner";`,
		`ALTER TABLE "public"."u" OWNER TO "bad'role";`,
		`ALTER TABLE "public"."v" OWNER TO "x$$; DROP ROLE postgres; --";`,
		`GRANT SELECT ON TABLE "public"."t" TO "report.reader";`,
		"",
	}, "\n")
	out, calls, failed, err := runPgRestore(t, dump, map[string]string{"PGDATABASE": "app_db", "PG_OWNER_ROLE": "my-app"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if failed {
		t.Error("pgrestore.sh wrote .step-failed on success")
	}
	for _, want := range []string{
		`CREATE ROLE "my-app" NOSUPERUSER NOCREATEDB NOCREATEROLE LOGIN`,
		`SELECT 1 FROM pg_database WHERE datname = 'app_db'`,
		`CREATE DATABASE "app_db" OWNER "my-app";`,
		`CREATE ROLE "app_owner" NOSUPERUSER NOCREATEDB NOCREATEROLE NOLOGIN`,
		`CREATE ROLE "report.reader" NOSUPERUSER NOCREATEDB NOCREATEROLE NOLOGIN`,
		"-d app_db -f ",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("psql calls missing %q:\n%s", want, calls)
		}
	}
	for _, bad := range []string{"bad'role", "DROP ROLE"} {
		if strings.Contains(calls, bad) {
			t.Errorf("psql got unsafe dump role %q:\n%s", bad, calls)
		}
	}
	for _, want := range []string{"WARN: skipping role with unsupported name bad'role", "WARN: skipping role with unsupported name x$$; DROP ROLE postgres; --"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestPgRestoreOwnerDefaultsToDatabase(t *testing.T) {
	out, calls, _, err := runPgRestore(t, "SELECT 1;\n", map[string]string{"PGDATABASE": "app_db"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(calls, `CREATE DATABASE "app_db" OWNER "app_db";`) {
		t.Errorf("owner should default to PGDATABASE:\n%s", calls)
	}
}
