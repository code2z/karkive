package pipeline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"testing"
)

// requireShellcheckEnv makes TestShellcheck fail instead of skip when shellcheck is missing. CI sets it.
const requireShellcheckEnv = "KARKIVE_REQUIRE_SHELLCHECK"

// usageCodes depend on what the rest of the script uses: a variable assigned in a shared helper but read by only some stages (SC2034), or a helper function that only some stages call (SC2317, SC2329). In a helper they are reported only when every composed script triggers them, that is when no stage uses the thing at all.
var usageCodes = map[int]bool{2034: true, 2317: true, 2329: true}

type scComment struct {
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Level   string `json:"level"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c scComment) at(file string, line int) string {
	return fmt.Sprintf("%s:%d:%d: %s SC%d: %s", file, line, c.Column, c.Level, c.Code, c.Message)
}

// scriptFamily is one helper plus the bodies the operator puts after it.
type scriptFamily struct {
	dialect string // shellcheck --shell: Stage scripts run under /bin/sh (dash or BusyBox ash), Stream scripts under bash
	common  string // helper file, as reported in findings
	bodies  []familyBody
}

type familyBody struct {
	file     string // body file, as reported in findings
	composed string // what the container runs
	body     string
}

// TestShellcheck lints every embedded script the way the operator runs it: a Stage script is common.sh plus the stage body under /bin/sh, a Stream script is stream/common.sh plus backup.sh or restore.sh under bash. Findings point at the source file and line. runner/install-rclone.sh is checked on its own.
func TestShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		if os.Getenv(requireShellcheckEnv) != "" {
			t.Fatalf("shellcheck not found and %s is set", requireShellcheckEnv)
		}
		t.Skipf("shellcheck not found; set %s to fail instead", requireShellcheckEnv)
	}

	var findings []string
	for _, fam := range scriptFamilies(t) {
		findings = append(findings, checkFamily(t, sc, fam)...)
	}

	rclone, err := os.ReadFile("../../runner/install-rclone.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range runShellcheck(t, sc, "sh", string(rclone)) {
		findings = append(findings, c.at("runner/install-rclone.sh", c.Line))
	}

	sort.Strings(findings)
	for _, f := range findings {
		t.Error(f)
	}
}

func scriptFamilies(t *testing.T) []scriptFamily {
	t.Helper()
	stage := scriptFamily{dialect: "sh", common: "scripts/common.sh"}
	for _, dir := range []struct {
		fsys    fs.FS
		name    string
		compose func(string) (string, error)
	}{
		{backupScripts, "scripts/backup", BackupScript},
		{restoreScripts, "scripts/restore", RestoreScript},
	} {
		for _, name := range shellFiles(t, dir.fsys, dir.name) {
			composed, err := dir.compose(name)
			if err != nil {
				t.Fatal(err)
			}
			body, err := fs.ReadFile(dir.fsys, path.Join(dir.name, name))
			if err != nil {
				t.Fatal(err)
			}
			stage.bodies = append(stage.bodies, familyBody{file: path.Join(dir.name, name), composed: composed, body: string(body)})
		}
	}

	stream := scriptFamily{dialect: "bash", common: "scripts/stream/common.sh"}
	for _, name := range shellFiles(t, streamScripts, "scripts/stream") {
		if name == "common.sh" {
			continue
		}
		composed, err := StreamScript(name)
		if err != nil {
			t.Fatal(err)
		}
		body, err := streamScripts.ReadFile("scripts/stream/" + name)
		if err != nil {
			t.Fatal(err)
		}
		stream.bodies = append(stream.bodies, familyBody{file: "scripts/stream/" + name, composed: composed, body: string(body)})
	}

	if len(stage.bodies) == 0 || len(stream.bodies) == 0 {
		t.Fatalf("found %d Stage and %d Stream scripts", len(stage.bodies), len(stream.bodies))
	}
	return []scriptFamily{stage, stream}
}

func shellFiles(t *testing.T, fsys fs.FS, dir string) []string {
	t.Helper()
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sh") {
			names = append(names, e.Name())
		}
	}
	return names
}

// checkFamily lints each composed script and maps every finding back to the helper or the body. A helper finding shows up once per composed script, so it is reported once, and usage-dependent ones only when all of them have it.
func checkFamily(t *testing.T, sc string, fam scriptFamily) []string {
	t.Helper()
	var out []string
	inCommon := map[scComment]int{}
	for _, b := range fam.bodies {
		if !strings.HasSuffix(b.composed, b.body) {
			t.Fatalf("%s: composed script does not end with the body", b.file)
		}
		prefixLines := strings.Count(b.composed[:len(b.composed)-len(b.body)], "\n")
		for _, c := range runShellcheck(t, sc, fam.dialect, b.composed) {
			if c.Line > prefixLines {
				out = append(out, c.at(b.file, c.Line-prefixLines))
			} else {
				inCommon[c]++
			}
		}
	}
	for c, n := range inCommon {
		if usageCodes[c.Code] && n < len(fam.bodies) {
			continue
		}
		out = append(out, c.at(fam.common, c.Line))
	}
	return out
}

func runShellcheck(t *testing.T, sc, dialect, script string) []scComment {
	t.Helper()
	cmd := exec.Command(sc, "--format=json1", "--shell="+dialect, "-")
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// Exit 1 means findings; anything else is a shellcheck error.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("shellcheck: %v\n%s", err, stderr.String())
		}
	}
	var res struct {
		Comments []scComment `json:"comments"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("shellcheck output: %v\n%s", err, stdout.String())
	}
	return res.Comments
}
