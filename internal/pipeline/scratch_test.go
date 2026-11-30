package pipeline

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// streamCommon returns scripts/stream/common.sh, whose functions the tests below call.
func streamCommon(t *testing.T) string {
	t.Helper()
	b, err := streamScripts.ReadFile("scripts/stream/common.sh")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runScratch sources the stream helpers with fake df/du (and optionally a fake awk) first on PATH, then runs body under bash.
// df reports dfAvailKiB free; du reports duUsedKiB used.
func runScratch(t *testing.T, dfAvailKiB, duUsedKiB, body string, env map[string]string, floatAwk bool) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	bin := t.TempDir()
	write := func(name, script string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("df", "printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\noverlay 200000000 100000000 "+dfAvailKiB+" 50%% /\\n'\n")
	write("du", "printf '"+duUsedKiB+"\\t%s\\n' \"$2\"\n")
	write("numfmt", "echo \"$3\"\n")
	if floatAwk {
		// Mimics mawk 1.3.4-20200120: a computed number at or above 2^31 prints as %.6g (5.23745e+10).
		realAwk, err := exec.LookPath("awk")
		if err != nil {
			t.Skip("awk not found")
		}
		write("awk", `prog=$1; shift
case "$prog" in
  *'* 1024'*) exec `+realAwk+` -v OFMT=%.6g -v CONVFMT=%.6g "$(printf '%s' "$prog" | sed 's/print \(\$[0-9]\) \* 1024/x = \1 * 1024; if (x >= 2147483648) printf "%.6g\\n", x; else print x/')" "$@" ;;
  *) exec `+realAwk+` "$prog" "$@" ;;
esac
`)
	}
	script := streamCommon(t) + "\n" + body + "\n"
	cmd := exec.Command(bash, "-c", script)
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "WORK_ROOT=" + t.TempDir()}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestScratchFreeIsWholeBytesAboveInt32(t *testing.T) {
	// 51146484 KiB free = 52373999616 bytes, above 2^31: the case mawk printed as 5.23745e+10.
	for _, floatAwk := range []bool{false, true} {
		out, err := runScratch(t, "51146484", "0", "scratch_free", nil, floatAwk)
		if err != nil {
			t.Fatalf("floatAwk=%v: %v\n%s", floatAwk, err, out)
		}
		if got := strings.TrimSpace(out); got != "52373999616" {
			t.Errorf("floatAwk=%v: scratch_free = %q, want 52373999616", floatAwk, got)
		}
	}
}

func TestScratchFreeCapsAtEmptyDirLimit(t *testing.T) {
	// 6 GiB emptyDir limit, 1 GiB already used, node has 48 GiB free: the budget is 5 GiB.
	out, err := runScratch(t, "51146484", "1048576", "scratch_free", map[string]string{"SCRATCH_LIMIT_BYTES": "6442450944"}, true)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := strings.TrimSpace(out); got != "5368709120" {
		t.Errorf("scratch_free = %q, want 5368709120", got)
	}
}

func TestNeedScratchFailsWhenObjectDoesNotFit(t *testing.T) {
	// 1 GiB emptyDir, node has 48 GiB free, object 2 GiB: must fail, not skip.
	out, err := runScratch(t, "51146484", "0", `need_scratch 2147483648 "the RDB"; echo reached`, map[string]string{"SCRATCH_LIMIT_BYTES": "1073741824"}, true)
	if err == nil || strings.Contains(out, "reached") {
		t.Fatalf("need_scratch passed an object larger than scratch:\n%s", out)
	}
	if !strings.Contains(out, "raise spec.persistence.size") {
		t.Errorf("missing hint in:\n%s", out)
	}
	if strings.Contains(out, "integer expression expected") {
		t.Errorf("bash could not compare the sizes:\n%s", out)
	}
}

func TestNeedScratchPassesWhenObjectFits(t *testing.T) {
	out, err := runScratch(t, "51146484", "0", `need_scratch 305135616 "the RDB"`, nil, true)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "scratch: the RDB needs about") || strings.Contains(out, "integer expression expected") {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestNeedScratchSkipsWhenDfUnreadable(t *testing.T) {
	out, err := runScratch(t, "n/a", "0", `need_scratch 305135616 "the RDB"`, nil, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "skipping the scratch check") {
		t.Errorf("want a skip warning, got:\n%s", out)
	}
}
