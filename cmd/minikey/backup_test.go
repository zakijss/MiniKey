package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/zakijss/minideck/ui"
)

// A backup made on one device opens on another with the passphrase alone,
// after a wrong one is refused; nothing in it is readable without it.
func TestBackupMovesAccounts(t *testing.T) {
	scr, _ := lookScreen(t)
	t.Cleanup(func(old func(*app, string, string) (string, bool)) func() {
		return func() { askPass = old }
	}(askPass))
	var answers []string
	askPass = func(*app, string, string) (string, bool) {
		if len(answers) == 0 {
			return "", false
		}
		p := answers[0]
		answers = answers[1:]
		return p, true
	}
	accts := []Account{{Issuer: "GitHub", Name: "alice", Secret: "JBSWY3DPEHPK3PXP", Algo: "SHA1", Digits: 6, Period: 30}}

	from := t.TempDir()
	a := &app{scr: scr, dir: from, devkey: []byte("device one"), accts: accts}
	answers = []string{"short", "short"}
	a.input = presses(ui.A)
	a.backup()
	if _, err := os.Stat(filepath.Join(from, backupName)); err == nil {
		t.Fatal("backed up with a short passphrase")
	}
	answers = []string{"correct horse battery", "correct horse batter"}
	a.input = presses(ui.A)
	a.backup()
	if _, err := os.Stat(filepath.Join(from, backupName)); err == nil {
		t.Fatal("backed up with passphrases that differ")
	}
	answers = []string{"correct horse battery", "correct horse battery"}
	a.input = presses(ui.A)
	a.backup()
	blob, err := os.ReadFile(filepath.Join(from, backupName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("JBSWY3")) || bytes.Contains(blob, []byte("GitHub")) {
		t.Fatal("the backup holds plain text")
	}

	to := t.TempDir()
	os.WriteFile(filepath.Join(to, backupName), blob, 0o600)
	t.Setenv("KEYFOB_IMPORT_DIRS", to)
	b := &app{scr: scr, dir: to, devkey: []byte("device two"), code: "UDLRAB"}
	answers = []string{"wrong passphrase", "correct horse battery"}
	b.input = presses(ui.A, ui.A) // the wrong-passphrase notice, then "Imported"
	b.importNew(true)
	if len(b.accts) != 1 || b.accts[0].Secret != accts[0].Secret {
		t.Fatalf("restored %+v", b.accts)
	}
	if got, err := loadVault(filepath.Join(to, "vault.enc"), b.devkey, b.code); err != nil || len(got) != 1 {
		t.Fatalf("vault on the new device: %v %+v", err, got)
	}
	// a start (not an asked import) doesn't ask for the passphrase
	answers = []string{"correct horse battery"}
	b.importNew(false)
	if len(answers) != 1 {
		t.Error("asked for the passphrase at start")
	}
}
