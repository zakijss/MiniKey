// MiniKey shows 2FA codes (TOTP). Accounts are imported once from a plain
// otpauth:// export (Ente Auth and others), sealed with the device key plus
// an unlock code entered on the buttons, and the plain-text export is
// deleted.
package main

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"image"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zakijss/minideck/analytics"
	"github.com/zakijss/minideck/appdir"
	"github.com/zakijss/minideck/secrets"
	"github.com/zakijss/minideck/tnet"
	"github.com/zakijss/minideck/ui"
	"github.com/zakijss/minideck/version"
)

const (
	minCode  = 6
	maxCode  = 16
	idleLock = 3 * time.Minute // unless Options › Auto-lock says otherwise
)

// The eight buttons an unlock code is made of, and how each is shown.
var codeKeys = map[ui.Button]byte{
	ui.Up: 'U', ui.Down: 'D', ui.Left: 'L', ui.Right: 'R',
	ui.A: 'A', ui.B: 'B', ui.X: 'X', ui.Y: 'Y',
}

// importDirs is where MiniKey looks for an export: its own folder and the
// root of the SD card.
func importDirs(dir string) []string {
	if v := os.Getenv("KEYFOB_IMPORT_DIRS"); v != "" {
		return strings.Split(v, ":")
	}
	return []string{dir, "/mnt/SDCARD"}
}

type app struct {
	scr    *ui.Screen
	input  <-chan ui.Event
	dir    string
	devkey []byte
	code   string
	accts  []Account
	list   ui.List
	cfg    Settings
	// filter is the X search: only the accounts whose names contain it
	// are listed ("" lists them all).
	filter string
	// skew is how far the device clock is behind internet time, once
	// checked (codes are only as right as the clock).
	skew    atomic.Int64
	checked atomic.Bool
	// mustLock is set when a press comes after a wait longer than the
	// auto-lock time then in effect (idle). Dialogs (a notice, the
	// keyboard, a new code) wait for a press with no timer of their own,
	// so whoever closed one may not be the owner. It stays set: raising
	// Auto-lock afterwards doesn't clear it.
	mustLock atomic.Bool
	idle     atomic.Int64 // a.cfg.idle(), for watch
}

// setCfg changes the settings, and the auto-lock time presses are checked
// against.
func (a *app) setCfg(c Settings) {
	a.cfg = c
	a.idle.Store(int64(c.idle()))
}

// watch passes the presses on, setting mustLock first when one comes
// after too long a wait.
func (a *app) watch(in <-chan ui.Event) <-chan ui.Event {
	out := make(chan ui.Event)
	go func() {
		defer close(out)
		last := time.Now()
		for ev := range in {
			if d := int64(time.Since(last)); d > cmp.Or(a.idle.Load(), int64(idleLock)) {
				a.mustLock.Store(true)
			}
			last = time.Now()
			out <- ev
		}
	}()
	return out
}

// stale reports whether a press came after a wait longer than the
// auto-lock time since the vault opened: MiniKey locks instead of going on.
func (a *app) stale() bool { return a.mustLock.Load() }

// maxSkew is how far off the clock may be before MiniKey corrects for it.
const maxSkew = 15 * time.Second

// now is the time codes are made for: the device clock, corrected when it
// is known to be off.
func (a *app) now() time.Time {
	d := time.Duration(a.skew.Load())
	if d > maxSkew || d < -maxSkew {
		return time.Now().Add(d)
	}
	return time.Now()
}

// clockURLs are the HTTPS servers checkClock asks, in turn.
var clockURLs = []string{"https://www.google.com/generate_204", "https://cloudflare.com/cdn-cgi/trace"}

// clockFloor: no correct time can be earlier than this release.
var clockFloor = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// clockRoots are the roots a certificate is checked against at the
// server's time (nil: the system's, or Go's fallback copy); tests set it.
var clockRoots *x509.CertPool

// checkClock compares the device clock with the Date header of an HTTPS
// server (certificates checked), without changing the system clock. It
// reports whether a server answered.
//
// With serverTime set (the device clock is years off, so every certificate
// would look not yet valid) the certificate chain is checked at the time
// the server reports instead, as MiniTop's clocksync does, and that time
// must not be before clockFloor.
func (a *app) checkClock(serverTime bool) bool {
	c := tnet.Client(4 * time.Second)
	if serverTime {
		// The chain is verified below, once the server's Date is known.
		// Nothing secret is sent and the body isn't read.
		// No redirects: the chain is checked for the host asked, and an
		// unverified answer must not send the check to another one.
		c = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
		}}
	}
	for _, u := range clockURLs {
		t0 := time.Now()
		resp, err := c.Get(u)
		if err != nil {
			continue
		}
		resp.Body.Close()
		d, err := http.ParseTime(resp.Header.Get("Date"))
		if err != nil {
			continue
		}
		if serverTime {
			pu, _ := url.Parse(u) // the host asked, never one an answer named
			if err := verifyAt(resp, pu.Hostname(), d); err != nil {
				log.Printf("clock: %v", err)
				continue
			}
		}
		// Date has whole seconds: take the middle of that second, and of
		// the round trip.
		local := t0.Add(time.Since(t0) / 2)
		a.skew.Store(int64(d.Add(500 * time.Millisecond).Sub(local)))
		a.checked.Store(true)
		return true
	}
	return false
}

// verifyAt checks the certificate chain of resp's server for host at time
// at, which must not be before clockFloor.
func verifyAt(resp *http.Response, host string, at time.Time) error {
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return errors.New("no certificate")
	}
	if at.Before(clockFloor) {
		return fmt.Errorf("server time %s is before %s", at.Format(time.DateOnly), clockFloor.Format(time.DateOnly))
	}
	certs := resp.TLS.PeerCertificates
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{DNSName: host, Roots: clockRoots, Intermediates: inter, CurrentTime: at})
	return err
}

// clockNote is shown under the title when the clock was corrected.
func (a *app) clockNote() string {
	d := time.Duration(a.skew.Load())
	if d <= maxSkew && d >= -maxSkew {
		return ""
	}
	dir := "slow"
	if d < 0 {
		d, dir = -d, "fast"
	}
	return fmt.Sprintf(" · clock %s %s, corrected", span(d), dir)
}

// span writes a duration the way people say it: 40 s, 12 min, 8 h, 8 h 5 min.
func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Round(time.Second).Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Round(time.Minute).Minutes()))
	case d >= 48*time.Hour: // a clock that was never set
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	m := int(d.Round(time.Minute).Minutes())
	if m%60 == 0 {
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// appName is the app's name in usage data (see minideck/analytics).
const appName = "MiniKey"

func main() {
	version.Flag("minikey")
	version.Note("minikey")
	scr, err := ui.Open()
	if err != nil {
		log.Fatal(err)
	}
	defer scr.Close()
	analytics.Start(appName)
	defer analytics.Close()
	a := &app{scr: scr, dir: appdir.Dir()}
	a.setCfg(loadSettings(a.dir))
	a.input = a.watch(ui.Input())
	exit := ui.Hint{Button: "B", Label: "Exit"}

	if !a.cfg.NoClockCheck && time.Now().Year() < 2025 {
		// Over Wi-Fi the clock can be corrected (for the codes only).
		scr.Alert("MiniKey", "Checking the clock…")
		if !a.checkClock(true) {
			scr.Message("MiniKey", "The clock isn't set, so codes would be wrong. Turn on Tweaks › System › Date and time › Set automatically via the internet, connect to Wi-Fi, then open MiniKey again.", exit)
			waitExit(a.input)
			return
		}
	}
	if err := secrets.EnsureDeviceKey(); err != nil {
		log.Printf("device key: %v", err)
	} else if a.devkey, err = secrets.DeviceKey(); err != nil {
		log.Printf("device key: %v", err)
	}
	if a.devkey == nil {
		scr.Message("MiniKey", "Can't read the device key in internal storage, so the vault can't be opened.", exit)
		waitExit(a.input)
		return
	}

	scr.AskAnalytics(a.input, appName) // before the vault is opened
	if !a.cfg.NoClockCheck && !a.checked.Load() {
		go a.checkClock(false) // while the code is typed
	}
	vault := filepath.Join(a.dir, "vault.enc")
	if _, err := os.Stat(vault); os.IsNotExist(err) {
		if !scr.Confirm(a.input, "MiniKey", "Choose an unlock code: 6 to 16 presses of the d-pad and A, B, X, Y. Longer is safer; 10 or more is best.", "Set code") {
			return
		}
		code, ok := a.newCode("Choose an unlock code")
		if !ok {
			return
		}
		a.code = code
		if !a.save() {
			return
		}
	} else if !a.unlock(vault) {
		return
	}
	a.mustLock.Store(false) // the time the code took to type isn't idle time
	a.importNew(false)
	a.run()
}

func waitExit(input <-chan ui.Event) {
	for ev := range input {
		if ev.Pressed && (ev.Button == ui.B || ev.Button == ui.Menu) {
			return
		}
	}
}

// ---- unlock code entry ----

// readCode asks for a code. START finishes, SELECT deletes the last press,
// MENU cancels.
func (a *app) readCode(title, msg string) (string, bool) {
	var code []byte
	for {
		a.drawCode(title, msg, len(code))
		ev, ok, frame := a.scr.Next(a.input)
		if !ok {
			return "", false
		}
		if frame || !ev.Pressed || ev.Repeat {
			continue
		}
		if k, isKey := codeKeys[ev.Button]; isKey {
			if len(code) < maxCode {
				code = append(code, k)
			}
			msg = ""
			continue
		}
		switch ev.Button {
		case ui.Select:
			if len(code) > 0 {
				code = code[:len(code)-1]
			}
		case ui.Start:
			if len(code) > 0 {
				return string(code), true
			}
		case ui.Menu:
			return "", false
		}
	}
}

func (a *app) drawCode(title, msg string, n int) {
	s := a.scr
	s.Background()
	top := s.Header("MiniKey", title)
	// one dot per press, empty rings for the minimum still to go
	slots := max(n, minCode)
	gap := 36 // half of it even, so every dot sits on the 2-pixel grid
	x0 := ui.W/2 - (slots-1)*gap/2
	cy := top + 70
	for i := 0; i < slots; i++ {
		x := float64(x0 + i*gap)
		if i < n {
			s.Circle(x, float64(cy), 10, ui.Text)
		} else {
			s.Ring(x, float64(cy), 10, 2, 1, ui.Line)
		}
	}
	s.TextCenter(ui.W/2, cy+28, fmt.Sprintf("%d presses", n), ui.Small, ui.Muted)
	if msg != "" {
		for i, l := range ui.Wrap(ui.Body, msg, 520) {
			s.TextCenter(ui.W/2, cy+64+i*ui.LineHeight(ui.Body), l, ui.Body, ui.Warn)
		}
	}
	s.TextCenter(ui.W/2, ui.H-110, "Use the d-pad and A, B, X, Y", ui.Small, ui.Muted)
	s.Footer(ui.Hint{Button: "START", Label: "Done"}, ui.Hint{Button: "SELECT", Label: "Delete"}, ui.Hint{Button: "MENU", Label: "Cancel"})
	s.Present()
}

// newCode asks for a new code twice.
func (a *app) newCode(title string) (string, bool) {
	msg := ""
	for {
		c1, ok := a.readCode(title, msg)
		if !ok {
			return "", false
		}
		if len(c1) < minCode {
			msg = fmt.Sprintf("Use at least %d presses.", minCode)
			continue
		}
		c2, ok := a.readCode("Enter the same code again", "")
		if !ok {
			return "", false
		}
		if c1 != c2 {
			msg = "The two codes didn't match. Try again."
			continue
		}
		return c1, true
	}
}

// unlock asks for the code until the vault opens. Each wrong try makes the
// next wait longer, and the count outlasts closing the app.
func (a *app) unlock(vault string) bool {
	msg := ""
	lockPath := lockoutPath()
	lk := loadLockout(lockPath, readClock())
	// Before 1.3.2 the record was on the card: keep the worse of the two.
	old := filepath.Join(a.dir, "lockout.json")
	if o := loadLockout(old, readClock()); o.Fails > lk.Fails {
		lk = o
		if err := lk.save(lockPath); err != nil {
			log.Printf("lockout: %v", err)
		}
	}
	os.Remove(old)
	for {
		if left := lk.remaining(readClock()); left > 0 {
			a.lockedOut(left)
		}
		code, ok := a.readCode("Enter your unlock code", msg)
		if !ok {
			return false
		}
		// Count the try as wrong until the vault opens, so switching off
		// during the slow check doesn't escape the count.
		try := lk
		try.fail(readClock())
		if err := try.save(lockPath); err != nil {
			log.Printf("lockout: %v", err)
		}
		var accts []Account
		var err error
		a.wait("Unlocking…", func() { accts, err = openVault(vault, a.devkey, code) })
		if err == nil {
			if err := resetLockout(lockPath); err != nil {
				log.Printf("lockout: %v", err)
			}
			a.code, a.accts = code, accts
			return true
		}
		if err != ErrWrongCode {
			// the vault couldn't be read: not a wrong code, so the try
			// doesn't count
			if err := lk.save(lockPath); err != nil {
				log.Printf("lockout: %v", err)
			}
			a.scr.Message("MiniKey", "Can't read the vault: "+err.Error(), ui.Hint{Button: "B", Label: "Exit"})
			waitExit(a.input)
			return false
		}
		lk.fail(readClock()) // the wait starts now, not before the check
		if err := lk.save(lockPath); err != nil {
			log.Printf("lockout: %v", err)
		}
		msg = "That code didn't open the vault."
	}
}

// openVault opens the vault: loadVault, or a stand-in in tests.
var openVault = loadVault

// lockedOut counts down a wait earned by wrong codes. It sleeps rather than
// watching the wall clock, so setting the clock doesn't end it.
func (a *app) lockedOut(wait time.Duration) {
	for left := (wait + time.Second - 1).Truncate(time.Second); left > 0; left -= time.Second {
		a.scr.Alert("Wrong code", fmt.Sprintf("Try again in %d s.", int(left.Seconds())))
		time.Sleep(time.Second)
	}
	drain(a.input)
}

// sealTime is about how long opening or sealing the vault takes on the
// device (PBKDF2 with 200000 rounds: deliberately slow, it is what protects
// the codes if the device is stolen).
const sealTime = 4500 * time.Millisecond

// wait runs fn while a ring fills over the expected time, so the slow
// unlock doesn't look like a frozen screen.
func (a *app) wait(msg string, fn func()) {
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	start := time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		s := a.scr
		s.Background()
		top := s.Header("MiniKey", "")
		cy := float64(top + 130)
		frac := min(0.95, float64(time.Since(start))/float64(sealTime))
		s.Ring(float64(ui.W/2), cy, 40, 6, 1, ui.Line)
		s.Ring(float64(ui.W/2), cy, 40, 6, frac, ui.Text)
		s.TextCenter(ui.W/2, int(cy)+64, msg, ui.Heading, ui.Text)
		for i, l := range ui.Wrap(ui.Small, "This takes a few seconds: it's what keeps your codes safe.", 520) {
			s.TextCenter(ui.W/2, int(cy)+96+i*ui.LineHeight(ui.Small), l, ui.Small, ui.Muted)
		}
		s.Present()
		select {
		case <-done:
			return
		case <-tick.C:
		}
	}
}

// drain drops the presses made meanwhile, until none comes for 30 ms:
// input is watch's relay, which holds none itself and passes them on one at
// a time.
func drain(input <-chan ui.Event) {
	for {
		select {
		case _, ok := <-input:
			if !ok {
				return
			}
		case <-time.After(30 * time.Millisecond):
			return
		}
	}
}

// save seals the accounts; it reports false (after telling the user) if it
// couldn't.
func (a *app) save() bool {
	var err error
	a.wait("Saving…", func() { err = saveVault(filepath.Join(a.dir, "vault.enc"), a.devkey, a.code, a.accts) })
	if err != nil {
		a.scr.Notice(a.input, "Couldn't save", err.Error()+". Check that the card has free space.")
		return false
	}
	return true
}

// importNew adds any export it finds and deletes the plain-text file once
// the vault holding its codes is safely written. Links it can't use are
// kept beside it in a .skipped file, which isn't read again. With asked set, it also
// says when there was nothing to import.
func (a *app) importNew(asked bool) {
	var add []Account
	if asked { // a backup asks for its passphrase: not at every start
		add = a.readBackups()
		if a.stale() {
			return
		}
	}
	files := findExports(importDirs(a.dir))
	if len(files) == 0 && len(add) == 0 {
		if asked {
			a.scr.Notice(a.input, "Nothing to import", "Copy your export (a .txt file of otpauth:// links, such as Ente Auth's plain-text export) or a "+backupName+" into App/MiniKey or the card's root folder, then choose Import again.")
		}
		return
	}
	var done []string // exports read, safe to delete once sealed
	skipped := 0
	left := map[string][]string{} // the links of each export that were skipped
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			log.Printf("import %s: %v", f, err)
			continue
		}
		got, sk := ParseExport(string(b))
		add = append(add, got...)
		skipped += len(sk)
		left[f] = sk
		done = append(done, f)
	}
	merged, n := Merge(a.accts, add)
	old, k := a.accts, a.selKey()
	a.accts = merged
	defer a.reselect(k)
	if !a.save() {
		a.accts = old
		return
	}
	var gone []string
	for _, f := range done {
		// what wasn't imported is kept first; if that fails, so is the export
		if sk := left[f]; len(sk) > 0 {
			if err := os.WriteFile(f+".skipped", []byte(strings.Join(sk, "\n")+"\n"), 0600); err != nil {
				log.Printf("keep skipped links of %s: %v", f, err)
				continue
			}
		}
		if err := shred(f); err != nil {
			log.Printf("delete %s: %v", f, err)
			continue
		}
		gone = append(gone, filepath.Base(f))
	}
	body := fmt.Sprintf("Added %d accounts", n)
	if dup := len(add) - n; dup > 0 {
		body += fmt.Sprintf(" (%d already here)", dup)
	}
	body += "."
	if skipped > 0 {
		body += fmt.Sprintf(" Skipped %d links that aren't time-based codes; they are kept in a .skipped file beside the export.", skipped)
	}
	if len(gone) > 0 {
		body += " Deleted the plain-text " + strings.Join(gone, ", ") + "."
	}
	if len(gone) < len(done) {
		body += " Couldn't delete every export: remove it from the card yourself."
	}
	a.scr.Notice(a.input, "Imported", body)
}

// askPass asks for a backup's passphrase on the keyboard; tests replace it.
var askPass = func(a *app, title, hint string) (string, bool) {
	return a.scr.Prompt(a.input, title, "", hint, true)
}

// readBackups opens the backups on the card, asking for each one's
// passphrase until it opens or is cancelled.
func (a *app) readBackups() []Account {
	var out []Account
	for _, f := range findBackups(importDirs(a.dir)) {
		for {
			p, ok := askPass(a, "Backup passphrase", "the passphrase "+filepath.Base(f)+" was made with")
			if !ok || a.stale() {
				break
			}
			var got []Account
			var err error
			a.wait("Opening backup…", func() { got, err = readBackup(f, p) })
			if err == nil {
				out = append(out, got...)
				break
			}
			msg := "That passphrase didn't open the backup."
			if err != ErrWrongCode {
				msg = "Can't read the backup: " + err.Error()
			}
			a.scr.Notice(a.input, "Not restored", msg)
			if err != ErrWrongCode || a.stale() {
				break
			}
		}
	}
	return out
}

// backup writes the accounts to backupName in the app folder, sealed with a
// passphrase typed twice, for moving them to another device.
func (a *app) backup() {
	p, ok := askPass(a, "Choose a backup passphrase", fmt.Sprintf("at least %d characters", minPass))
	if !ok || a.stale() {
		return
	}
	if len([]rune(p)) < minPass {
		a.scr.Notice(a.input, "Too short", fmt.Sprintf("Use at least %d characters: the backup can be copied and tried away from this device.", minPass))
		return
	}
	if p2, ok := askPass(a, "Enter the passphrase again", ""); !ok || a.stale() {
		return
	} else if p2 != p {
		a.scr.Notice(a.input, "Not backed up", "The two passphrases didn't match.")
		return
	}
	var err error
	a.wait("Saving…", func() { err = writeBackup(filepath.Join(a.dir, backupName), p, a.accts) })
	if err != nil {
		a.scr.Notice(a.input, "Couldn't back up", err.Error()+". Check that the card has free space.")
		return
	}
	a.scr.Notice(a.input, "Backed up", "Wrote App/MiniKey/"+backupName+", sealed with your passphrase only. Copy it into App/MiniKey on the other device and choose Import codes there. Anyone with the file and the passphrase can read your codes.")
}

// ---- the codes ----

// view is the positions in a.accts of the accounts the list shows: in the
// order of Options › Sort accounts, and only those the search matches.
func (a *app) view() []int { return matching(a.accts, order(a.accts, a.cfg.byName()), a.filter) }

// index is the position in a.accts of the account on row i of the list.
func (a *app) index(i int) int { return a.view()[i] }

// selKey is the key of the selected account, "" when none is.
func (a *app) selKey() string {
	if v := a.view(); a.list.Sel >= 0 && a.list.Sel < len(v) {
		return a.accts[v[a.list.Sel]].key()
	}
	return ""
}

// reselect selects the account with key k again after the list's order
// changed, so the selection stays on the same account.
func (a *app) reselect(k string) {
	for i, j := range a.view() {
		if a.accts[j].key() == k {
			a.list.Sel = i
			return
		}
	}
}

func (a *app) items(now time.Time) []ui.Item {
	v := a.view()
	out := make([]ui.Item, len(v))
	for i, j := range v {
		x := a.accts[j]
		sub := ""
		if x.Issuer != "" {
			sub = x.Name
		}
		if x.Pinned {
			sub = strings.TrimSuffix("Pinned · "+sub, " · ")
		}
		out[i] = ui.Item{Label: x.Title(), Sub: sub, Detail: Group(x.Code(now))}
	}
	return out
}

func (a *app) run() {
	last := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		analytics.Screen("Codes")
		if a.stale() {
			return
		}
		if len(a.accts) == 0 {
			if !a.empty() {
				return
			}
			continue
		}
		if a.filter != "" && len(a.view()) == 0 {
			a.filter = "" // its last match was removed
		}
		a.drawList()
		select {
		case <-tick.C:
			if time.Since(last) > a.cfg.idle() {
				return
			}
		case ev, ok := <-a.input:
			if !ok || a.stale() {
				return
			}
			if !ev.Pressed {
				continue
			}
			switch ev.Button {
			case ui.A:
				if !a.detail() {
					return
				}
			case ui.Y:
				if !a.settings() {
					return
				}
			case ui.X:
				if !a.search() {
					return
				}
			case ui.L2, ui.R2:
				a.list.Sel = jump(a.titles(), a.list.Sel, ev.Button == ui.R2, a.cfg.byName())
			case ui.Select:
				a.scr.Appearance(a.input)
			case ui.B:
				if a.filter == "" {
					return
				}
				// back to every account, still on the one selected
				j := a.index(a.list.Sel)
				a.filter = ""
				a.list.Sel = slices.Index(a.view(), j)
			case ui.Menu:
				return
			default:
				a.list.Handle(ev)
			}
			last = time.Now() // after the action: a long one isn't idle time
		}
	}
}

func (a *app) drawList() {
	s := a.scr
	now := a.now()
	a.list.Items = a.items(now)
	if a.list.Sel >= len(a.list.Items) {
		a.list.Sel = len(a.list.Items) - 1
	}
	// Accounts can have different periods (30 s, 60 s): the countdown is
	// the selected one's.
	x := a.accts[a.index(max(a.list.Sel, 0))]
	period, left := x.Period, x.Left(now)
	count := fmt.Sprintf("%d accounts", len(a.accts))
	jumpHint, back := "Jump", ui.Hint{Button: "B", Label: "Lock"}
	if a.cfg.byName() {
		jumpHint = "A-Z"
	}
	if a.filter != "" {
		count = fmt.Sprintf("%d of %d match “%s”", len(a.list.Items), len(a.accts), a.filter)
		back.Label = "All"
	}
	top := s.StaticFrame("MiniKey", ui.Fit(ui.Small, count+fmt.Sprintf(" · new code in %d s", left)+a.clockNote(), ui.W-60),
		ui.Hint{Button: "A", Label: "Show"}, ui.Hint{Button: "X", Label: "Search"}, ui.Hint{Button: "Y", Label: "Options"},
		ui.Hint{Button: "L2/R2", Label: jumpHint}, back)
	col := ui.Text
	if left <= 5 {
		col = ui.Warn
	}
	s.Bar(image.Rect(24, top, ui.W-24, top+4), float64(left)/float64(period), col)
	a.list.Draw(s, image.Rect(20, top+12, ui.W-26, ui.H-58))
	s.Present()
}

// detail shows the selected code large, with a countdown ring and the next
// code (unless Options › Next code hides it); UP and DOWN go through the
// other accounts in the list. It reports false when it closed because
// nothing was pressed for the auto-lock time, so the caller locks too.
func (a *app) detail() bool {
	if a.list.Sel < 0 || a.list.Sel >= len(a.view()) {
		return true
	}
	opened := time.Now()
	x := a.accts[a.index(a.list.Sel)]
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		s := a.scr
		now := a.now()
		left := x.Left(now)
		s.Background()
		sub := x.Name
		if x.Issuer == "" {
			sub = "" // the title is the name already
		}
		top := s.Header(x.Title(), sub)
		card := image.Rect(60, top+16, ui.W-60, ui.H-70)
		s.Panel(card, 26)
		cx := ui.W / 2
		col := ui.Text
		if left <= 5 {
			col = ui.Warn
		}
		s.Ring(float64(cx), float64(card.Min.Y+70), 42, 6, float64(left)/float64(x.Period), col)
		s.TextCenter(cx, card.Min.Y+70-ui.LineHeight(ui.Heading)/2, fmt.Sprint(left), ui.Heading, col)
		s.TextCenter(cx, card.Min.Y+132, Group(x.Code(now)), ui.Display, ui.Text)
		if !a.cfg.HideNext {
			next := x.Code(now.Add(time.Duration(left) * time.Second))
			s.TextCenter(cx, card.Min.Y+190, "Next  "+Group(next), ui.Body, ui.Muted)
		}
		if n := len(a.view()); n > 1 {
			s.TextCenter(cx, card.Max.Y-44, fmt.Sprintf("%d of %d", a.list.Sel+1, n), ui.Small, ui.Faint)
		}
		s.Footer(ui.Hint{Button: "UP/DOWN", Label: "Other accounts"}, ui.Hint{Button: "B", Label: "Back"})
		s.Present()
		select {
		case <-tick.C:
			if time.Since(opened) > a.cfg.idle() {
				return false
			}
		case ev, ok := <-a.input:
			if !ok {
				return false
			}
			if ev.Pressed && (ev.Button == ui.B || ev.Button == ui.Menu || ev.Button == ui.A) {
				return true
			}
			if ev.Pressed && (ev.Button == ui.Up || ev.Button == ui.Down) {
				a.list.Handle(ev)
				x = a.accts[a.index(a.list.Sel)]
			}
			opened = time.Now()
		}
	}
}

// search asks for part of a name and lists only the accounts that have it;
// an empty search lists them all again. It reports false when the keyboard
// was left open longer than the auto-lock time, so the caller locks.
func (a *app) search() bool {
	q, ok := a.scr.Prompt(a.input, "Search accounts", a.filter, "part of a service or account name", false)
	if a.stale() {
		return false
	}
	if !ok {
		return true
	}
	q = strings.TrimSpace(q)
	if q != "" && len(matching(a.accts, order(a.accts, false), q)) == 0 {
		a.scr.Notice(a.input, "No matches", "No account has “"+q+"” in its name.")
		return true
	}
	a.filter, a.list.Sel = q, 0
	return true
}

// titles are the names of the rows in the list, top to bottom.
func (a *app) titles() []string {
	var out []string
	for _, j := range a.view() {
		out = append(out, a.accts[j].Title())
	}
	return out
}

// empty is shown while the vault has no accounts; false means exit.
func (a *app) empty() bool {
	a.scr.Message("MiniKey", "No codes yet. Copy your export (a .txt file of otpauth:// links) or a "+backupName+" into App/MiniKey or the card's root folder, then press A to import it. MiniKey deletes the plain-text file afterwards.",
		ui.Hint{Button: "A", Label: "Import"}, ui.Hint{Button: "B", Label: "Exit"})
	for ev := range a.input {
		if !ev.Pressed {
			continue
		}
		switch ev.Button {
		case ui.A:
			a.importNew(true)
			return true
		case ui.B, ui.Menu:
			return false
		}
	}
	return false
}

// options is the Y menu's rows, built again after every change.
func (a *app) options() []ui.Item {
	x := a.accts[a.index(a.list.Sel)]
	who := x.Name // which account, when the title is a service's
	if x.Issuer == "" {
		who = ""
	}
	items := []ui.Item{
		{Label: "Import codes", Sub: "From a .txt export or a backup on the card", Chevron: true},
		{Label: "Change unlock code", Chevron: true},
		{Label: "Rename " + x.Title(), Sub: "The name the list shows", Chevron: true},
		{Label: "Remove " + x.Title(), Sub: who, Chevron: true},
		{Label: "Pin " + x.Title(), Sub: "Lists it first"},
	}
	if x.Pinned {
		items[4] = ui.Item{Label: "Unpin " + x.Title(), Sub: "Lists it with the others"}
	}
	items = append(items, settingRows(a.cfg)...)
	items = append(items, ui.Item{Label: "Back up with a passphrase", Sub: "To move the codes to another device", Chevron: true})
	return append(items, ui.AboutItem(appName), ui.AppearanceItem(), ui.AnalyticsItem(appName))
}

// settings is the Y menu; false means exit: it, or a dialog opened from
// it, was left untouched for the auto-lock time (after changing the code
// the vault stays open). The rows
// that change a setting step with A and RIGHT, back with LEFT, and the menu
// stays open; the others close it.
func (a *app) settings() bool {
	analytics.Screen("Settings")
	l := ui.List{Items: a.options()}
	last := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		top := a.scr.StaticFrame("Options", "", ui.Hint{Button: "A", Label: "Choose"}, ui.Hint{Button: "B", Label: "Back"})
		l.Draw(a.scr, image.Rect(20, top, ui.W-26, ui.H-58))
		a.scr.Present()
		var frame <-chan time.Time
		if ui.NeedsFrame() {
			frame = time.After(ui.FrameDelay)
		}
		var ev ui.Event
		select {
		case <-frame:
			continue
		case <-tick.C:
			if time.Since(last) > a.cfg.idle() {
				return false
			}
			continue
		case e, ok := <-a.input:
			if !ok {
				return true
			}
			ev = e
		}
		// a press after too long a wait (here or in a dialog opened from
		// here) locks before it changes anything
		if a.stale() {
			return false
		}
		if !ev.Pressed {
			continue
		}
		last = time.Now()
		d := 0
		switch ev.Button {
		case ui.A, ui.Right:
			d = 1
		case ui.Left:
			d = -1
		case ui.B, ui.Menu:
			return true
		}
		it := l.Selected()
		if it == nil || d == 0 {
			l.Handle(ev)
			continue
		}
		switch {
		case it.Value != nil:
			old, k := a.cfg, a.selKey()
			a.setCfg(a.cfg.change(it.Value, d))
			if err := saveSettings(a.dir, a.cfg); err != nil {
				a.setCfg(old)
				a.scr.Notice(a.input, "Couldn't save", err.Error()+". Check that the card has free space.")
			}
			a.reselect(k) // a new order keeps the same account selected
		case ev.Button != ui.A:
			l.Handle(ev)
			continue
		case it.Label == "Appearance":
			a.scr.Appearance(a.input)
		case it.Label == "Usage data":
			a.scr.Analytics(a.input, appName)
		case it.Label == "About":
			a.scr.About(a.input, appName)
		case it.Label == "Back up with a passphrase":
			a.backup()
		default:
			a.option(l.Sel)
			return !a.stale()
		}
		if a.stale() {
			return false
		}
		l.Items = a.options()
		last = time.Now() // after the action: a long one isn't idle time
	}
}

// option does one of the action rows in Options.
func (a *app) option(i int) {
	switch i {
	case 0:
		a.importNew(true)
	case 1:
		code, ok := a.newCode("Choose a new unlock code")
		if !ok || a.stale() {
			return
		}
		old := a.code
		a.code = code
		if !a.save() {
			a.code = old
			return
		}
		a.scr.Notice(a.input, "MiniKey", "Unlock code changed.")
	case 2:
		j := a.index(a.list.Sel)
		name, ok := a.scr.Prompt(a.input, "Rename account", a.accts[j].Title(), "the service's name", false)
		name = strings.TrimSpace(name)
		if !ok || a.stale() || name == "" || name == a.accts[j].Title() {
			return
		}
		a.edit(j, func(x *Account) { x.Issuer = name })
	case 3:
		j := a.index(a.list.Sel)
		x := a.accts[j]
		if !a.scr.Confirm(a.input, "Remove "+x.Title()+"?", "Its codes will be gone from this device. Make sure you can still sign in another way.", "Remove") || a.stale() {
			return
		}
		old := a.accts
		a.accts = append(append([]Account(nil), old[:j]...), old[j+1:]...)
		if !a.save() {
			a.accts = old
		}
	case 4:
		a.edit(a.index(a.list.Sel), func(x *Account) { x.Pinned = !x.Pinned })
	}
}

// edit changes account j and seals the vault, putting it back if that
// fails. The selection stays on the account wherever it moves to.
func (a *app) edit(j int, fn func(*Account)) {
	old, k := a.accts, a.selKey()
	a.accts = slices.Clone(old)
	fn(&a.accts[j])
	if !a.save() {
		a.accts = old
	}
	a.reselect(k)
}
