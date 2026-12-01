package pipeline

import (
	"os/exec"
	"strings"
	"testing"
)

// metaTSVersion runs meta_ts_version from stream/restore.sh under bash with the stream helpers, on a .meta body. restore.sh itself starts a restore when sourced, so only the function is cut out of it.
func metaTSVersion(t *testing.T, meta string) (stdout, stderr string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	b, err := streamScripts.ReadFile("scripts/stream/restore.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	start := strings.Index(script, "meta_ts_version() {")
	if start < 0 {
		t.Fatal("restore.sh has no meta_ts_version()")
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatal("meta_ts_version() is not closed")
	}
	fn := script[start : start+end+3]
	cmd := exec.Command(bash, "-c", streamCommon(t)+"\n"+fn+`meta_ts_version "$META"`+"\n")
	cmd.Env = []string{"META=" + meta, "LANG=en_US.UTF-8"}
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("meta_ts_version: %v\n%s", err, errOut.String())
	}
	return out.String(), errOut.String()
}

func TestStreamRestoreReadsTSVersionThroughCheck(t *testing.T) {
	b, err := streamScripts.ReadFile("scripts/stream/restore.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `ts_ver="$(meta_ts_version "$meta")"`) {
		t.Error("restore_postgres must read ts_ver through meta_ts_version")
	}
	if strings.Contains(s, `ts_ver="$(printf '%s\n' "$meta" | sed`) {
		t.Error("restore_postgres still reads SRC_TS_VERSION unchecked")
	}
}

func TestMetaTSVersionKeepsVersions(t *testing.T) {
	for _, v := range []string{"2.14.2", "2.0.0-rc4", "2.33.0-dev", "1.7"} {
		meta := "SRC_PG_VERSION=16.4\nSRC_TS_VERSION=" + v + "\nDUMP_STARTED_AT=2026-12-01T00:00:00Z\n"
		out, errOut := metaTSVersion(t, meta)
		if got := strings.TrimSpace(out); got != v {
			t.Errorf("%s: got %q\n%s", v, got, errOut)
		}
	}
}

func TestMetaTSVersionDropsUnsafeValues(t *testing.T) {
	for _, v := range []string{
		"2.14.2'; DROP DATABASE x; --",
		"2.14.2' OR '1'='1",
		"2.14.2 ",
		"2.14.2\nSRC_TS_VERSION=2.14.3",
		"2.14.2-é",
		"2.14.2-rc3-w",
		"2..1",
		"v2.14.2",
	} {
		out, errOut := metaTSVersion(t, "SRC_PG_VERSION=16.4\nSRC_TS_VERSION="+v+"\n")
		if out != "" {
			t.Errorf("%q passed the check as %q", v, out)
		}
		if !strings.Contains(errOut, "WARN: ignoring SRC_TS_VERSION") || !strings.Contains(errOut, strings.ReplaceAll(v, "SRC_TS_VERSION=", "")) {
			t.Errorf("%q: missing WARN in:\n%s", v, errOut)
		}
	}
	// A missing key or .meta is not an error: no output, no WARN, and the target default is used.
	for _, meta := range []string{"", "SRC_PG_VERSION=16.4\nSRC_TS_VERSION=\n"} {
		if out, errOut := metaTSVersion(t, meta); out != "" || errOut != "" {
			t.Errorf("meta %q: out=%q err=%q", meta, out, errOut)
		}
	}
}
