package pipeline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runHelpers runs body after a helper script under shell, with stub commands first on PATH. Each stub is a /bin/sh script body.
func runHelpers(t *testing.T, shell, helper, body string, env map[string]string, stubs map[string]string) (string, error) {
	t.Helper()
	sh, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s not found", shell)
	}
	bin := t.TempDir()
	for name, script := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(sh, "-c", helper+"\n"+body+"\n")
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// stageShell is the /bin/sh of the Debian-based images (dash), or sh where dash is missing.
func stageShell(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("dash"); err == nil {
		return "dash"
	}
	return "sh"
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	return -1
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestStagePipelineInitMarksFailureOnNonZeroExit(t *testing.T) {
	for _, tc := range []struct {
		exit       string
		wantFailed bool
	}{{"exit 3", true}, {"exit 0", false}} {
		work := t.TempDir()
		_, err := runHelpers(t, stageShell(t), CommonScript(), "pipeline_init\n"+tc.exit, map[string]string{"WORKDIR": work}, nil)
		if tc.wantFailed && exitCode(err) != 3 {
			t.Errorf("%s: exit %d, want 3", tc.exit, exitCode(err))
		}
		if got := fileExists(filepath.Join(work, ".step-failed")); got != tc.wantFailed {
			t.Errorf("%s: .step-failed written=%v, want %v", tc.exit, got, tc.wantFailed)
		}
	}
}

func TestStagePipelineInitNeedsADirectory(t *testing.T) {
	out, err := runHelpers(t, stageShell(t), CommonScript(), "pipeline_init\necho after", nil, nil)
	if exitCode(err) != 1 || strings.Contains(out, "after") || !strings.Contains(out, "STEP_DIR, DATA_DIR, or WORKDIR required") {
		t.Errorf("exit %d, output:\n%s", exitCode(err), out)
	}
}

func TestStageUnknownEncryptionMethodFails(t *testing.T) {
	out, err := runHelpers(t, stageShell(t), CommonScript(), "echo after", map[string]string{"ENCRYPTION_METHOD": "rot13"}, nil)
	if exitCode(err) != 1 || strings.Contains(out, "after") || !strings.Contains(out, "unknown ENCRYPTION_METHOD rot13") {
		t.Errorf("exit %d, output:\n%s", exitCode(err), out)
	}
}

func TestStageWaitForReturnsOnMarker(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, ".step-dump-done"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runHelpers(t, stageShell(t), CommonScript(), `pipeline_init
wait_for "$WORKDIR/.step-dump-done" dump
echo after`, map[string]string{"WORKDIR": work}, map[string]string{"sleep": "exit 0"})
	if err != nil || !strings.Contains(out, "after") {
		t.Errorf("err=%v, output:\n%s", err, out)
	}
}

func TestStageWaitForAbortsWhenAPeerFailed(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, ".step-failed"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runHelpers(t, stageShell(t), CommonScript(), `pipeline_init
wait_for "$WORKDIR/.step-dump-done" dump
echo after`, map[string]string{"WORKDIR": work}, map[string]string{"sleep": "exit 0"})
	if exitCode(err) != 1 || strings.Contains(out, "after") || !strings.Contains(out, "peer stage failed") {
		t.Errorf("exit %d, output:\n%s", exitCode(err), out)
	}
}

func TestStageAlreadyDoneExitSkipsWork(t *testing.T) {
	work := t.TempDir()
	marker := filepath.Join(work, ".step-fetch-done")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runHelpers(t, stageShell(t), CommonScript(), `pipeline_init
already_done_exit "$MARKER" fetch
echo work`, map[string]string{"WORKDIR": work, "MARKER": marker}, nil)
	if err != nil || strings.Contains(out, "work") {
		t.Errorf("err=%v, output:\n%s", err, out)
	}
	if fileExists(filepath.Join(work, ".step-failed")) {
		t.Error("a skipped stage must not write .step-failed")
	}
}

func TestStageLogFileOnTheVolume(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		enabled string
		want    bool
	}{{"true", true}, {"yes", true}, {"1", true}, {"false", false}, {"", false}} {
		logFile := filepath.Join(root, "logs", "pod.log")
		_ = os.Remove(logFile)
		_, err := runHelpers(t, stageShell(t), CommonScript(), `pipeline_init
log "hello"`, map[string]string{"WORKDIR": filepath.Join(root, "pod"), "WORKDIR_ROOT": root, "HOSTNAME": "pod", "LOG_FILE_ENABLED": tc.enabled}, nil)
		if err != nil {
			t.Fatalf("LOG_FILE_ENABLED=%q: %v", tc.enabled, err)
		}
		b, _ := os.ReadFile(logFile)
		if got := strings.Contains(string(b), "hello"); got != tc.want {
			t.Errorf("LOG_FILE_ENABLED=%q: logged to file=%v, want %v", tc.enabled, got, tc.want)
		}
	}
}

func TestStreamTruthy(t *testing.T) {
	out, err := runHelpers(t, "bash", streamCommon(t), `for v in 1 yes YES true TRUE 0 no false True ""; do
  if truthy "$v"; then echo "$v=y"; else echo "$v=n"; fi
done`, nil, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := "1=y\nyes=y\nYES=y\ntrue=y\nTRUE=y\n0=n\nno=n\nfalse=n\nTrue=n\n=n\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestStreamZstdLevelFallsBackToThree(t *testing.T) {
	for in, want := range map[string]string{"": "3", "9": "9", "19": "19", "-1": "3", "fast": "3", "3 ; rm": "3"} {
		out, err := runHelpers(t, "bash", streamCommon(t), "zstd_level", map[string]string{"COMPRESSION_LEVEL": in}, nil)
		if err != nil || strings.TrimSpace(out) != want {
			t.Errorf("COMPRESSION_LEVEL=%q: got %q (err %v), want %q", in, out, err, want)
		}
	}
}

func TestStreamDecompressBySuffix(t *testing.T) {
	stubs := map[string]string{
		"zstd": "cat >/dev/null; echo zstd",
		"pigz": "exit 1", // missing pigz: falls back to gzip
		"gzip": "cat >/dev/null; echo gzip",
	}
	for obj, want := range map[string]string{
		"mysqldump-db-2026.sql.zst.gpg": "zstd",
		"redis-2026.rdb.zst.age":        "zstd",
		"mysqldump-db-2026.sql.gz.gpg":  "gzip",
		"pg_dump-db-2026.dump.gpg":      "raw",
	} {
		out, err := runHelpers(t, "bash", streamCommon(t), `echo raw | decompress_stream "$OBJ"`, map[string]string{"OBJ": obj}, stubs)
		if err != nil || strings.TrimSpace(out) != want {
			t.Errorf("%s: got %q (err %v), want %q", obj, out, err, want)
		}
	}
}

func TestStreamS3LatestByModTimeNotName(t *testing.T) {
	stubs := map[string]string{"rclone": `printf '%s\n' '2026-12-02 03:00:00|pg_dump-app-2026-11-30-03-00-00.dump.gpg' '2026-12-01 03:00:00|pg_dump-app-2026-12-01-03-00-00.dump.gpg'`}
	out, err := runHelpers(t, "bash", streamCommon(t), `S3_PREFIX=s3:bucket/app
s3_latest 'pg_dump-*'`, nil, stubs)
	if err != nil || strings.TrimSpace(out) != "pg_dump-app-2026-11-30-03-00-00.dump.gpg" {
		t.Errorf("got %q (err %v)", out, err)
	}
}

func TestStreamS3PruneIsBestEffort(t *testing.T) {
	run := t.TempDir()
	stubs := map[string]string{"rclone": `case "$1" in
  lsf) echo "access denied" >&2; exit 1 ;;
  *) echo "unexpected rclone $1" >&2; exit 2 ;;
esac`}
	out, err := runHelpers(t, "bash", streamCommon(t), `S3_PREFIX=s3:bucket/app
s3_prune 'pg_dump-*'
echo after`, map[string]string{"RUN_DIR": run}, stubs)
	if err != nil || !strings.Contains(out, "WARN: listing for prune failed") || !strings.Contains(out, "access denied") || !strings.Contains(out, "after") || strings.Contains(out, "unexpected") {
		t.Errorf("err=%v, output:\n%s", err, out)
	}
}

func TestStreamReportObjectWritesTerminationMessage(t *testing.T) {
	msg := filepath.Join(t.TempDir(), "termination-log")
	out, err := runHelpers(t, "bash", streamCommon(t), `report_object "app/pgdump/pg_dump-app-1.dump.gpg" 1677721 4`, map[string]string{"TERMINATION_MESSAGE_PATH": msg}, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(msg)
	if err != nil {
		t.Fatal(err)
	}
	if want := "object=app/pgdump/pg_dump-app-1.dump.gpg\nsize=1677721\nduration=4\n"; string(b) != want {
		t.Errorf("got %q, want %q", b, want)
	}
}

func TestStreamReportObjectIsBestEffort(t *testing.T) {
	out, err := runHelpers(t, "bash", streamCommon(t), `report_object key 1 1
echo after`, map[string]string{"TERMINATION_MESSAGE_PATH": filepath.Join(t.TempDir(), "missing", "termination-log")}, nil)
	if err != nil || !strings.Contains(out, "WARN: could not write") || !strings.Contains(out, "after") {
		t.Errorf("err=%v, output:\n%s", err, out)
	}
}
