package accounts_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/store"
)

func backup(t *testing.T, o accounts.Options) []byte {
	t.Helper()
	var b bytes.Buffer
	left, err := accounts.Backup(ctx, o, &b)
	must(t, err)
	if len(left) > 0 {
		t.Errorf("left out: %+v", left)
	}
	return b.Bytes()
}

// entry is one file in a tar.
type entry struct {
	name string
	body []byte
	kind byte
}

func unpack(t *testing.T, b []byte) (out []entry) {
	t.Helper()
	for tr := tar.NewReader(bytes.NewReader(b)); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		must(t, err)
		body, err := io.ReadAll(tr)
		must(t, err)
		out = append(out, entry{h.Name, body, h.Typeflag})
	}
}

func pack(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.kind, Mode: 0o600, Size: int64(len(e.body))}
		if e.kind == tar.TypeSymlink || e.kind == tar.TypeLink {
			h.Linkname = "eve-mcp.db"
		}
		must(t, tw.WriteHeader(h))
		_, err := tw.Write(e.body)
		must(t, err)
	}
	must(t, tw.Close())
	return b.Bytes()
}

// tree is every file under dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel = filepath.ToSlash(rel); d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		out[rel] = string(b)
		return err
	}))
	return out
}

func entriesIn(t *testing.T, dir string) (out []string) {
	t.Helper()
	l, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range l {
		out = append(out, e.Name())
	}
	return out
}

func TestBackup_RestoreRoundTrip(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed Marlow")
	f.Character(f.B, 8, "Abe Norrin")
	must(t, f.Shared().AddAudit(ctx, store.AuditEntry{At: time.Unix(1, 0), UserID: f.A.ID, Tool: "list_characters", Outcome: "ok"}))
	login := f.Login(f.A)
	b := backup(t, f.Options)
	names := []string{}
	for _, e := range unpack(t, b) {
		names = append(names, e.name)
		if e.kind != tar.TypeReg {
			t.Errorf("%s is of kind %c", e.name, e.kind)
		}
	}
	want := []string{"eve-mcp.db", "users/" + f.Admin.ID + ".db", "users/" + f.A.ID + ".db", "users/" + f.B.ID + ".db"}
	if !slices.Equal(names, want) {
		t.Errorf("in the backup: %v, want %v", names, want)
	}
	// Long texts only: a short one is in so many encrypted bytes by chance.
	for _, x := range []string{"Zed Marlow", "Abe Norrin", "list_characters", "CREATE TABLE", "SQLite format"} {
		if bytes.Contains(b, []byte(x)) {
			t.Errorf("%q can be read in the backup", x)
		}
	}

	// Life goes on: Bert is removed, Carl comes.
	must(t, f.Remove(ctx, f.B.ID))
	must(t, f.Add(ctx, accounts.NewUser{Name: "Carl", DiscordID: "1004"}))
	carl := f.User("1004")
	r, err := accounts.Restore(ctx, f.Options, bytes.NewReader(b))
	must(t, err)
	if r.Users != 3 || r.Removed != 0 || len(r.Missing) != 0 {
		t.Errorf("%+v", r)
	}
	if _, ok, err := f.ByDiscord(ctx, "1004"); err != nil || !ok {
		t.Errorf("the running server lost a user before the restart: %v", err)
	}
	f.Close()
	var log bytes.Buffer
	f.Options.Log = slog.New(slog.NewTextHandler(&log, nil))
	f.Reopen()
	if !slices.Equal(userNames(t, f), []string{"Admin", "Anna", "Bert"}) {
		t.Errorf("users: %v", userNames(t, f))
	}
	if got := namesOf(t, f, f.A); !slices.Equal(got, []string{"Zed Marlow"}) {
		t.Errorf("Anna has %v", got)
	}
	if cut, err := f.Shared().CutOff(ctx); err != nil || !cut {
		t.Errorf("not cut off: %v", err)
	}
	// Old logins stay dead even when everybody is let in.
	must(t, f.CutOff(ctx, false))
	if _, _, err := f.Caller(ctx, login.Access); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("an old access token: %v", err)
	}
	if _, err := f.Renew(ctx, login.Refresh, accounts.LocalClient); !errors.Is(err, accounts.ErrEnded) {
		t.Errorf("an old refresh token: %v", err)
	}
	old, _ := filepath.Glob(filepath.Join(f.Options.Dir, "before-restore-*"))
	if len(old) != 1 {
		t.Fatalf("kept: %v", old)
	}
	if _, err := os.Stat(filepath.Join(old[0], "users", carl.ID+".db")); err != nil {
		t.Errorf("Carl's file is not kept: %v", err)
	}
	if l := log.String(); !strings.Contains(l, filepath.Base(old[0])) || strings.Contains(l, "Anna") || strings.Contains(l, "Bert") {
		t.Errorf("log: %s", l)
	}
	if len(f.Alerts()) > 0 {
		t.Errorf("alerts: %v", f.Alerts())
	}
	// The next start leaves it alone.
	f.Close()
	before := tree(t, f.Options.Dir)
	f.Reopen()
	f.Close()
	if after := tree(t, f.Options.Dir); !slices.Equal(slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after))) {
		t.Errorf("changed again: %v", slices.Sorted(maps.Keys(after)))
	}
}

// What waited when the backup was made may have been approved since.
func TestRestore_NoActionWaits(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	now := time.Now()
	st := f.Of(f.A).Store
	must(t, st.SetOptions(ctx, 7, []string{"act_social"}, store.Synced{}))
	must(t, st.AskAction(ctx, store.Action{CharacterID: 7, Option: "act_social", Kind: "mail", Body: []byte("{}")}, now))
	b := backup(t, f.Options)
	if _, err := accounts.Restore(ctx, f.Options, bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	if l, err := st.WaitingActions(ctx, now); err != nil || len(l) != 1 {
		t.Errorf("before the restart: %v %v", l, err)
	}
	f.Close()
	f.Reopen()
	st = f.Of(f.A).Store
	if l, err := st.WaitingActions(ctx, now); err != nil || len(l) != 0 {
		t.Errorf("still waiting: %v %v", l, err)
	}
	if l, err := st.PastActions(ctx, now, 5); err != nil || len(l) != 1 || l[0].State != store.ActionVoid {
		t.Errorf("past: %v %v", l, err)
	}
}

func userNames(t *testing.T, f *accountstest.Fixture) (out []string) {
	t.Helper()
	l, err := f.List(ctx)
	must(t, err)
	for _, u := range l {
		out = append(out, u.Name)
	}
	return out
}

func namesOf(t *testing.T, f *accountstest.Fixture, u accounts.User) []string {
	t.Helper()
	return names(t, f.Of(u))
}

// A new server has the empty databases of its first start.
func TestRestore_OnANewServer(t *testing.T) {
	f := accountstest.New(t)
	f.Character(f.A, 7, "Zed")
	b := backup(t, f.Options)
	n := accountstest.New(t)
	n.Close()
	n.Options.Dir, n.Options.Key = t.TempDir(), f.Options.Key
	n.Reopen()
	_, err := accounts.Restore(ctx, n.Options, bytes.NewReader(b))
	must(t, err)
	n.Close()
	n.Reopen()
	if got := namesOf(t, n, f.A); !slices.Equal(got, []string{"Zed"}) {
		t.Errorf("Anna has %v", got)
	}
}

func TestBackup_NoDatabase(t *testing.T) {
	f := accountstest.New(t)
	f.Options.Dir = t.TempDir()
	var b bytes.Buffer
	if _, err := accounts.Backup(ctx, f.Options, &b); err == nil || b.Len() > 0 {
		t.Errorf("%v, %d bytes", err, b.Len())
	}
	if l := entriesIn(t, f.Options.Dir); len(l) > 0 {
		t.Errorf("made %v", l)
	}
}

type brokenPipe struct{ left int }

func (p *brokenPipe) Write(b []byte) (int, error) {
	if p.left -= len(b); p.left < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(b), nil
}

func TestBackup_Failures(t *testing.T) {
	f := accountstest.New(t)
	whole := len(backup(t, f.Options))
	fails := func(what string, out io.Writer) {
		t.Helper()
		if _, err := accounts.Backup(ctx, f.Options, out); err == nil {
			t.Errorf("%s: no error", what)
		}
	}
	for _, n := range []int{0, 5000, whole - 1} {
		fails(fmt.Sprintf("cut off after %d bytes", n), &brokenPipe{n})
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := accounts.Backup(ended, f.Options, io.Discard); err == nil {
		t.Error("interrupted: no error")
	}
	f.Close()
	defer f.Reopen()
	for _, path := range []string{userFile(f, f.Admin), filepath.Join(f.Options.Dir, "eve-mcp.db")} {
		undo := damage(t, path)
		fails("damaged: "+path, io.Discard)
		undo()
	}
}

// damage spoils the end of a file, which nothing reads when it opens it.
func damage(t *testing.T, path string) (undo func()) {
	t.Helper()
	good, err := os.ReadFile(path)
	must(t, err)
	bad := bytes.Clone(good)
	for i := len(bad) - 8192; i < len(bad); i++ {
		bad[i] ^= 0xff
	}
	must(t, os.WriteFile(path, bad, 0o600))
	return func() { must(t, os.WriteFile(path, good, 0o600)) }
}

// One person's bad file must not cost everybody else their backup, and a
// restore must not take that person for one who was being removed.
func TestBackup_LeavesOutABadFile(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, path string){
		"damaged": func(t *testing.T, path string) { damage(t, path) },
		"gone":    func(t *testing.T, path string) { must(t, os.Remove(path)) },
		"junk":    func(t *testing.T, path string) { must(t, os.WriteFile(path, []byte("junk"), 0o600)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := accountstest.New(t)
			f.Character(f.B, 8, "Abe")
			f.Close() // Windows deletes no open file
			spoil(t, userFile(f, f.A))
			var b bytes.Buffer
			left, err := accounts.Backup(ctx, f.Options, &b)
			must(t, err)
			if len(left) != 1 || left[0].Name != "Anna" {
				t.Errorf("left out: %+v", left)
			}
			if n := len(unpack(t, b.Bytes())); n != 3 {
				t.Errorf("%d files", n)
			}
			r, err := accounts.Restore(ctx, f.Options, &b)
			must(t, err)
			if r.Users != 2 || r.Removed != 0 || !slices.Equal(r.Missing, []string{"Anna"}) {
				t.Errorf("%+v", r)
			}
			f.Reopen()
			if got := userNames(t, f); !slices.Equal(got, []string{"Admin", "Anna", "Bert"}) {
				t.Errorf("users: %v", got)
			}
			if !slices.Contains(f.Alerts(), "user_file_unusable") {
				t.Error("no alert at the start")
			}
			if got := names(t, f.Of(f.B)); !slices.Equal(got, []string{"Abe"}) {
				t.Errorf("Bert has %v", got)
			}
			must(t, f.Remove(ctx, f.A.ID)) // the way out
		})
	}
}

// A user who was being removed is in the backup without a file, or with the
// rest of one. A restore finishes the removal.
func TestBackup_UserBeingRemoved(t *testing.T) {
	for name, file := range map[string]bool{"file gone": false, "file still there": true} {
		t.Run(name, func(t *testing.T) {
			f := accountstest.New(t)
			f.Close()
			st, err := accounts.OpenShared(f.Options.Dir, f.Options.Key)
			must(t, err)
			must(t, st.SetRemoving(ctx, f.A.ID))
			must(t, st.Close())
			if !file {
				must(t, os.Remove(userFile(f, f.A)))
			}
			b := backup(t, f.Options)
			if l := entriesIn(t, f.Options.Dir); len(l) != 2 {
				t.Errorf("left behind: %v", l)
			}
			r, err := accounts.Restore(ctx, f.Options, bytes.NewReader(b))
			must(t, err)
			if r.Users != 2 || r.Removed != 1 || len(r.Missing) != 0 {
				t.Errorf("%+v", r)
			}
			f.Reopen()
			if got := userNames(t, f); !slices.Equal(got, []string{"Admin", "Bert"}) {
				t.Errorf("%v", got)
			}
		})
	}
}

func TestRestore_Refuses(t *testing.T) {
	f := accountstest.New(t)
	good := backup(t, f.Options)
	all := unpack(t, good)
	shared, admin, anna, bert := all[0], all[1], all[2], all[3]
	other := accountstest.New(t)
	otherFiles := unpack(t, backup(t, other.Options))
	named := func(e entry, name string) entry { e.name = name; return e }
	damaged := slices.Clone(shared.body)
	clear(damaged[8192:12288])

	// Something laid ready before stays, whatever comes after.
	_, err := accounts.Restore(ctx, f.Options, bytes.NewReader(good))
	must(t, err)
	before := tree(t, f.Options.Dir)
	for name, c := range map[string]struct {
		tar  []byte
		says string
	}{
		"nothing":             {nil, "not complete"},
		"no tar":              {bytes.Repeat([]byte("junk "), 1000), "not a backup"},
		"cut inside a file":   {good[:len(good)/2], "not complete"},
		"cut between files":   {good[:len(good)-1024-512-len(bert.body)], "not complete"},
		"cut in the end mark": {good[:len(good)-512], "not complete"},
		"empty tar":           {pack(t), "eve-mcp.db"},
		"no shared file":      {pack(t, admin, anna, bert), "eve-mcp.db"},
		"no admin":            {pack(t, shared, anna, bert), "admin"},
		"twice":               {pack(t, shared, admin, anna, anna, bert), "twice"},
		"twice, with a dot":   {pack(t, shared, admin, anna, named(anna, "./"+anna.name), bert), "twice"},
		"traversal":           {pack(t, shared, admin, anna, bert, named(anna, "users/../../x.db")), "does not belong"},
		"dots":                {pack(t, named(shared, "././eve-mcp.db"), admin, anna, bert), "does not belong"},
		"absolute":            {pack(t, shared, admin, anna, bert, named(anna, "/etc/passwd")), "does not belong"},
		"other name":          {pack(t, shared, admin, anna, bert, named(anna, "eve-items.db")), "does not belong"},
		"journal":             {pack(t, shared, admin, anna, bert, named(anna, "eve-mcp.db-journal")), "does not belong"},
		"upper case":          {pack(t, shared, admin, anna, bert, named(anna, "users/"+strings.Repeat("A", 32)+".db")), "does not belong"},
		"directory":           {pack(t, shared, admin, anna, bert, entry{name: "users/", kind: tar.TypeDir}), "does not belong"},
		"link":                {pack(t, shared, admin, anna, entry{name: bert.name, kind: tar.TypeSymlink}), "does not belong"},
		"hard link":           {pack(t, shared, admin, anna, entry{name: bert.name, kind: tar.TypeLink}), "does not belong"},
		"empty file":          {pack(t, shared, admin, anna, entry{name: bert.name, kind: tar.TypeReg}), "size"},
		"other server":        {pack(t, otherFiles...), "EVE_MCP_SECRET_KEY"},
		"other server's user": {pack(t, shared, admin, anna, bert, otherFiles[2]), "no user"},
		"swapped files":       {pack(t, shared, admin, named(anna, bert.name), named(bert, anna.name)), "EVE_MCP_SECRET_KEY"},
		"user as shared":      {pack(t, named(anna, "eve-mcp.db"), admin, anna, bert), "EVE_MCP_SECRET_KEY"},
		"damaged":             {pack(t, named(entry{body: damaged, kind: tar.TypeReg}, "eve-mcp.db"), admin, anna, bert), "eve-mcp.db"},
	} {
		_, err := accounts.Restore(ctx, f.Options, bytes.NewReader(c.tar))
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want %q", name, err, c.says)
		}
		if after := tree(t, f.Options.Dir); !maps.Equal(before, after) {
			t.Errorf("%s: the data changed", name)
			before = after
		}
	}
	o := f.Options
	o.AdminDiscordID = f.A.DiscordID // the server would not start with it
	if _, err := accounts.Restore(ctx, o, bytes.NewReader(good)); err == nil || !strings.Contains(err.Error(), "DISCORD_OWNER_ID") {
		t.Errorf("a member as the admin: %v", err)
	}
}

// A header may promise far more than there is room for.
func TestRestore_TooLarge(t *testing.T) {
	f := accountstest.New(t)
	var b bytes.Buffer
	must(t, tar.NewWriter(&b).WriteHeader(&tar.Header{Name: "eve-mcp.db", Typeflag: tar.TypeReg, Size: 1 << 40}))
	if _, err := accounts.Restore(ctx, f.Options, &b); err == nil || !strings.Contains(err.Error(), "size") {
		t.Error(err)
	}
}

func TestRestore_ReplacesOneLaidReady(t *testing.T) {
	f := accountstest.New(t)
	first := backup(t, f.Options)
	must(t, f.Add(ctx, accounts.NewUser{Name: "Carl", DiscordID: "1004"}))
	second := backup(t, f.Options)
	for _, b := range [][]byte{first, second} {
		_, err := accounts.Restore(ctx, f.Options, bytes.NewReader(b))
		must(t, err)
	}
	if l := entriesIn(t, f.Options.Dir); !slices.Equal(l, []string{"eve-mcp.db", "restore", "users"}) {
		t.Errorf("%v", l)
	}
	f.Close()
	f.Reopen()
	if got := userNames(t, f); !slices.Contains(got, "Carl") {
		t.Errorf("%v", got)
	}
}

func TestOpen_CleansUpAnUnfinishedRestore(t *testing.T) {
	f := accountstest.New(t)
	b := backup(t, f.Options)
	_, err := accounts.Restore(ctx, f.Options, bytes.NewReader(b))
	must(t, err)
	f.Close()
	must(t, os.Rename(filepath.Join(f.Options.Dir, "restore"), filepath.Join(f.Options.Dir, "restore-partial-1")))
	f.Reopen()
	if l := entriesIn(t, f.Options.Dir); !slices.Equal(l, []string{"eve-mcp.db", "users"}) {
		t.Errorf("%v", l)
	}
	if cut, err := f.Shared().CutOff(ctx); err != nil || cut {
		t.Errorf("it was used: %v", err)
	}
}

var errCrash = errors.New("crash")

// Whatever step a swap is cut short at, once or twice, the next one completes
// it: all new files in place, all old ones kept, none mixed.
func TestSwapIn_CrashAnywhere(t *testing.T) {
	put := func(dir string, files map[string]string) {
		for name, body := range files {
			path := filepath.Join(dir, filepath.FromSlash(name))
			must(t, os.MkdirAll(filepath.Dir(path), 0o700))
			must(t, os.WriteFile(path, []byte(body), 0o600))
		}
	}
	old := map[string]string{"eve-mcp.db": "old", "eve-mcp.db-journal": "old journal", "users/a.db": "old a", "users/a.db-journal": "old a journal", "users/c.db": "old c"}
	staged := map[string]string{"eve-mcp.db": "new", "users/a.db": "new a", "users/b.db": "new b"}
	quiet := slog.New(slog.DiscardHandler)
	at := time.Date(2026, 12, 22, 4, 15, 0, 0, time.UTC)

	// run swaps and fails at step n; done is false when it did.
	run := func(dir string, n int) (done bool) {
		err := accounts.SwapIn(dir, at, quiet, func() error {
			if n--; n < 0 {
				return errCrash
			}
			return nil
		})
		if err != nil && !errors.Is(err, errCrash) {
			t.Fatal(err)
		}
		return err == nil
	}
	const never = 1000
	setups := map[string]map[string]string{"in use": old, "no users yet": {"eve-mcp.db": "old"}, "empty": {}}
	for name, had := range setups {
		want := map[string]string{"./": "", "users/": "", "eve-items.db": "items"}
		maps.Copy(want, staged)
		if len(had) > 0 {
			want["before-restore-20261222T041500Z/"] = ""
			for k, v := range had {
				want["before-restore-20261222T041500Z/"+k] = v
				if strings.HasPrefix(k, "users/") {
					want["before-restore-20261222T041500Z/users/"] = ""
				}
			}
		}
		points := 0
		for first, done := 0, false; !done; first++ {
			for second := 0; ; second++ {
				dir := t.TempDir()
				put(dir, had)
				put(dir, map[string]string{"eve-items.db": "items"})
				put(filepath.Join(dir, "restore"), staged)
				if done = run(dir, first); done {
					second = never
				}
				secondDone := done || run(dir, second)
				if !secondDone {
					run(dir, never)
				}
				if got := tree(t, dir); !maps.Equal(got, want) {
					t.Fatalf("%s, stopped at %d and %d: %v", name, first, second, got)
				}
				points++
				if secondDone {
					break
				}
			}
		}
		if points < 5 {
			t.Errorf("%s: only %d crashes tried", name, points)
		}
	}
}

// Two backups restored one after the other within a second, and one laid ready
// while another swap was cut short.
func TestSwapIn_KeepsEveryOldOne(t *testing.T) {
	dir := t.TempDir()
	at, quiet := time.Date(2026, 12, 22, 4, 15, 0, 0, time.UTC), slog.New(slog.DiscardHandler)
	put := func(sub, body string) {
		must(t, os.MkdirAll(filepath.Join(dir, sub, "users"), 0o700))
		must(t, os.WriteFile(filepath.Join(dir, sub, "eve-mcp.db"), []byte(body), 0o600))
	}
	go1 := func() error { return nil }
	put(".", "one")
	put("restore", "two")
	must(t, accounts.SwapIn(dir, at, quiet, go1))
	put("restore", "three")
	n := 3
	if err := accounts.SwapIn(dir, at, quiet, func() error {
		if n--; n == 0 {
			return errCrash
		}
		return nil
	}); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	put("restore", "four")
	must(t, accounts.SwapIn(dir, at, quiet, go1))
	got := []string{}
	for name, body := range tree(t, dir) {
		if strings.HasSuffix(name, "eve-mcp.db") {
			got = append(got, body)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"four", "one", "three", "two"}) {
		t.Errorf("%v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "eve-mcp.db")); string(b) != "four" {
		t.Errorf("in use: %s", b)
	}
}

const writerDir, writerKey, writerUser = "EVE_MCP_TEST_WRITER_DIR", "EVE_MCP_TEST_WRITER_KEY", "EVE_MCP_TEST_WRITER_USER"

// TestWriter is not a test: it is the other process of the next one. Each write
// changes some 60 pages in one transaction.
func TestWriter(t *testing.T) {
	dir := os.Getenv(writerDir)
	if dir == "" {
		t.Skip("only as another process")
	}
	key, err := hex.DecodeString(os.Getenv(writerKey))
	must(t, err)
	id := os.Getenv(writerUser)
	shared, err := accounts.OpenShared(dir, [32]byte(key))
	must(t, err)
	user, err := store.OpenUser(filepath.Join(dir, "users", id+".db"), id, secret.Derive([32]byte(key), "file user "+id))
	must(t, err)
	stop := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(stop) }()
	for i := 0; ; i++ {
		select {
		case <-stop:
			must(t, shared.Close())
			must(t, user.Close())
			return
		default:
		}
		body := strings.Repeat(string(rune('a'+i%26)), 250_000)
		must(t, shared.SetSetting(ctx, "load", body))
		must(t, user.SetSetting(ctx, "load", body))
		if i == 0 {
			fmt.Println("writing")
		}
	}
}

type slow struct{ w io.Writer }

func (s slow) Write(b []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	return s.w.Write(b)
}

// The server writes while "eve-mcp backup", another process, copies. Every copy
// must hold a whole transaction, never half of one.
func TestBackup_WhileAnotherProcessWrites(t *testing.T) {
	f := accountstest.New(t)
	f.Close()
	w := exec.Command(os.Args[0], "-test.run=^TestWriter$")
	w.Env = append(os.Environ(), writerDir+"="+f.Options.Dir, writerUser+"="+f.A.ID, writerKey+"="+hex.EncodeToString(f.Options.Key[:]))
	in, err := w.StdinPipe()
	must(t, err)
	out, err := w.StdoutPipe()
	must(t, err)
	must(t, w.Start())
	_, err = io.ReadFull(out, make([]byte, len("writing")))
	must(t, err)
	var rest bytes.Buffer
	read := make(chan struct{})
	go func() { _, _ = io.Copy(&rest, out); close(read) }()

	seen := map[string]bool{}
	whole := func(what string, s interface {
		GetSetting(context.Context, string) (string, bool, error)
		Check(context.Context) error
		Close() error
	}) {
		t.Helper()
		v, _, err := s.GetSetting(ctx, "load")
		if err = errors.Join(err, s.Check(ctx), s.Close()); err != nil {
			t.Fatalf("%s is not sound: %v", what, err)
		}
		if len(v) != 250_000 || strings.Trim(v, v[:1]) != "" {
			t.Fatalf("%s holds half a write", what)
		}
		seen[v[:1]] = true
	}
	open := func(path string) *store.User {
		t.Helper()
		u, err := store.OpenUser(path, f.A.ID, secret.Derive(f.Options.Key, "file user "+f.A.ID))
		must(t, err)
		return u
	}
	for range 5 {
		o := f.Options
		o.Dir = t.TempDir()
		_, err := accounts.Restore(ctx, o, bytes.NewReader(backup(t, f.Options)))
		must(t, err)
		dir := filepath.Join(o.Dir, "restore")
		shared, err := accounts.OpenShared(dir, o.Key)
		must(t, err)
		whole("the shared file", shared)
		whole("Anna's file", open(filepath.Join(dir, "users", f.A.ID+".db")))
	}
	// A backup is too quick for a write to fall into it, except by luck. These
	// copies are so slow that several would.
	for range 3 {
		path := filepath.Join(t.TempDir(), "copy.db")
		out, err := os.Create(path)
		must(t, err)
		live := open(userFile(f, f.A))
		must(t, errors.Join(live.Copy(ctx, slow{out}), live.Close(), out.Close()))
		whole("a slow copy", open(path))
	}
	must(t, in.Close())
	<-read
	if err := w.Wait(); err != nil {
		t.Errorf("the writer failed: %v %s", err, rest.String())
	}
	if len(seen) < 3 {
		t.Errorf("hardly anything was written meanwhile: %v", seen)
	}
	f.Reopen()
}
