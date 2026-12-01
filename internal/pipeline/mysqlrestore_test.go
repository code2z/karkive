package pipeline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runMysqlRestore runs the composed Stage mysqlrestore.sh under dash (the /bin/sh of the Ubuntu-based MariaDB image) or sh, with the extract marker and the dump already in place.
// Stub mariadb and mysql on PATH append each call's arguments to a log and print nothing (so the target database does not exist); a stub sleep skips the final wait.
// It returns the combined output, the client call log, whether .step-failed was written, and the exit error.
func runMysqlRestore(t *testing.T, db string) (out, calls string, failed bool, err error) {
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
	client := `printf '%s\n' "$*" >> "$CLIENT_LOG"` + "\n"
	write("mariadb", client)
	write("mysql", client)
	write("sleep", "exit 0\n")

	root := t.TempDir()
	work := filepath.Join(root, "restore-pod")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".step-extract-done"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "dump"), []byte("CREATE TABLE t (id int);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clientLog := filepath.Join(t.TempDir(), "client.log")

	cmd := exec.Command(sh, "-c", MustRestoreScript("mysqlrestore.sh"))
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"CLIENT_LOG=" + clientLog,
		"WORKDIR=" + root,
		"HOSTNAME=restore-pod",
		"MYSQL_HOST=db.example",
		"MYSQL_USER=root",
		"MYSQL_PASSWORD=secret",
		"MYSQL_DATABASE=" + db,
	}
	b, err := cmd.CombinedOutput()
	c, readErr := os.ReadFile(clientLog)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	_, statErr := os.Stat(filepath.Join(work, ".step-failed"))
	return string(b), string(c), statErr == nil, err
}

func TestMysqlRestoreRejectsUnsafeDatabaseBeforeClient(t *testing.T) {
	for name, db := range map[string]string{
		"single quote":   "x' OR '1'='1",
		"backtick":       "x`; DROP DATABASE mysql; --",
		"double quote":   `x"y`,
		"space":          "app db",
		"dot":            "app.db",
		"equals":         "a=b",
		"non-ASCII":      "données",
		"command subst":  "$(id)",
		"newline inside": "app\ndb",
	} {
		t.Run(name, func(t *testing.T) {
			out, calls, failed, err := runMysqlRestore(t, db)
			if err == nil {
				t.Fatalf("mysqlrestore.sh exited 0:\n%s", out)
			}
			if calls != "" {
				t.Errorf("client ran before the name check:\n%s", calls)
			}
			if !strings.Contains(out, "ERROR: unsupported database name") {
				t.Errorf("missing error log in:\n%s", out)
			}
			if !failed {
				t.Error("mysqlrestore.sh did not write .step-failed")
			}
		})
	}
}

func TestMysqlRestoreAcceptsPlainDatabase(t *testing.T) {
	for _, db := range []string{"app_db", "my-app"} {
		out, calls, failed, err := runMysqlRestore(t, db)
		if err != nil {
			t.Fatalf("%s: %v\n%s", db, err, out)
		}
		if failed {
			t.Errorf("%s: mysqlrestore.sh wrote .step-failed on success", db)
		}
		for _, want := range []string{
			"WHERE SCHEMA_NAME = '" + db + "'",
			"CREATE DATABASE `" + db + "` CHARACTER SET utf8mb4",
			"--database=" + db,
		} {
			if !strings.Contains(calls, want) {
				t.Errorf("%s: client calls missing %q:\n%s", db, want, calls)
			}
		}
	}
}
