package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/servera-build/servera/internal/dbengine"
)

// A MongoDB backup holds the accounts of the database it was taken from. They come back into that
// database, and stay out of another environment's, whose own password they would replace.
func TestRestoreKeepsAnotherEnvironmentsAccounts(t *testing.T) {
	const leftOut = "--nsExclude 'admin.*'"
	command := func(engine string, keepAccounts bool) []string {
		t.Helper()
		cmd, err := restoreCommand(engine, keepAccounts)
		if err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	if got := command(dbengine.Mongo, false)[2]; strings.Contains(got, leftOut) {
		t.Errorf("into the same database: %s", got)
	}
	if got := command(dbengine.Mongo, true)[2]; !strings.Contains(got, leftOut) || !strings.Contains(got, "--drop") {
		t.Errorf("into another environment's: %s", got)
	}
	// Their backups hold no accounts.
	for _, engine := range []string{dbengine.Postgres, dbengine.MySQL} {
		if a, b := command(engine, false), command(engine, true); !slices.Equal(a, b) {
			t.Errorf("%s: %q became %q", engine, a, b)
		}
	}
}

// The root user of the backup, or of the database an import reads, must not replace this database's:
// the accounts are set aside while the data comes in, and taken over by a second command.
func TestMongoAccountsComeAfterTheData(t *testing.T) {
	bin := t.TempDir()
	for name, script := range map[string]string{
		"mongodump":    "echo dump",
		"mongorestore": `cat >/dev/null; echo "restore $*" >>"$SAID"; exit "$RESTORE_EXIT"`,
		"mongosh":      `echo "accounts after $RESTORED" >>"$SAID"; exit "$SHELL_EXIT"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // it has to be run
			t.Fatal(err)
		}
	}
	said := filepath.Join(t.TempDir(), "said")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SAID", filepath.ToSlash(said))
	restore, err := restoreCommand(dbengine.Mongo, false)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := importCommand(dbengine.Mongo)
	if err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string][]string{"restore": restore, "import": imported} {
		for _, c := range []struct {
			restore, shell string
			ok             bool
		}{{"0", "0", true}, {"1", "0", false}, {"0", "1", false}} {
			_ = os.Remove(said)
			t.Setenv("RESTORE_EXIT", c.restore)
			t.Setenv("SHELL_EXIT", c.shell)
			run := exec.Command(cmd[0], cmd[1:]...) //nolint:gosec // the agent's own command
			run.Stdin = strings.NewReader("backup")
			out, err := run.CombinedOutput()
			if (err == nil) != c.ok {
				t.Errorf("%s, mongorestore exits %s and mongosh %s: %v %s", name, c.restore, c.shell, err, out)
			}
			got, _ := os.ReadFile(said)
			if !strings.Contains(string(got), "--nsFrom admin.system.* --nsTo admin.servera_*") ||
				!strings.Contains(string(got), "\naccounts after "+c.restore+"\n") {
				t.Errorf("%s, mongorestore exits %s: %s", name, c.restore, got)
			}
		}
	}
}
