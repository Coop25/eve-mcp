package accounts

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

// What a restore leaves in the data directory.
const (
	partialPrefix = "restore-partial-" // being unpacked, or no longer wanted
	readyDir      = "restore"          // checked and complete; the next start uses it
	swapPrefix    = "restoring-"       // being put in place; the rest is the time
	oldPrefix     = "before-restore-"  // what was there before, same time
	timeFormat    = "20060102T150405Z"
)

// Far more than a server for a few people has, and little enough for a disk.
const (
	maxFile   = 1 << 30
	maxBackup = 4 << 30
)

var userFileName = regexp.MustCompile(`^` + usersDir + `/([0-9a-f]{32})\.db$`)

func (o Options) path(userID string) string {
	return filepath.Join(o.Dir, usersDir, userID+".db")
}

// Backup writes a tar with the shared database and every user's to out, all
// still encrypted. The server may be running, but in another process: see
// store.Shared.Copy. After an error what was written is worthless.
//
// Members whose file is damaged or lost are left out and returned: with a bad
// file in it, nobody could be restored. Restore knows them by its absence.
func Backup(ctx context.Context, o Options, out io.Writer) (left []User, err error) {
	if _, err := os.Stat(filepath.Join(o.Dir, sharedFile)); err != nil {
		return nil, fmt.Errorf("there is no database to back up: %w", err)
	}
	shared, err := OpenShared(o.Dir, o.Key)
	if err != nil {
		return nil, err
	}
	defer shared.Close()
	if err := shared.Check(ctx); err != nil {
		return nil, fmt.Errorf("%s: %w", sharedFile, err)
	}

	// Each file is copied here first: the server cannot write while that goes
	// on, and whoever reads out may be slow.
	tmp, err := os.CreateTemp(o.Dir, "backup-*.tmp")
	if err != nil {
		return nil, err
	}
	_ = os.Remove(tmp.Name()) // at once where that is possible, so that a crash leaves nothing
	defer func() { _, _ = tmp.Close(), os.Remove(tmp.Name()) }()
	b := &backup{tmp: tmp, tar: tar.NewWriter(out)}

	// The shared file says whose files belong with it. Who is added after it
	// was copied is in neither; who is removed meanwhile is missing one.
	var users []User
	err = b.add(sharedFile, func(w io.Writer) error {
		users, err = shared.Copy(ctx, w)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		var gone, bad bool
		err := b.add(usersDir+"/"+u.ID+".db", func(w io.Writer) (err error) {
			bad, err = o.copyUser(ctx, u.ID, w)
			if err != nil {
				now, ok, e := shared.UserBy(ctx, store.ByID, u.ID)
				gone = e == nil && (!ok || now.Removing)
			}
			return err
		})
		switch {
		case err == nil || gone:
		case bad && !u.Admin && ctx.Err() == nil:
			left = append(left, u)
		default:
			return nil, err
		}
	}
	return left, b.tar.Close()
}

// copyUser writes a user's file to w. bad means that it is the file's fault if
// there is an error.
func (o Options) copyUser(ctx context.Context, id string, w io.Writer) (bad bool, err error) {
	st, err := store.OpenUser(o.path(id), id, o.userKey(id))
	if err != nil {
		return true, err
	}
	if err := st.Check(ctx); err != nil {
		return true, errors.Join(err, st.Close())
	}
	return false, errors.Join(st.Copy(ctx, w), st.Close())
}

type backup struct {
	tmp  *os.File
	tar  *tar.Writer
	size int64
}

// add puts what fill writes into the tar.
func (b *backup) add(name string, fill func(io.Writer) error) error {
	if err := b.addFile(name, fill); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (b *backup) addFile(name string, fill func(io.Writer) error) error {
	if err := errors.Join(b.tmp.Truncate(0), rewind(b.tmp)); err != nil {
		return err
	}
	if err := fill(b.tmp); err != nil {
		return err
	}
	size, err := b.tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	// A backup that cannot be restored must not look like one.
	if b.size += size; size > maxFile || b.size > maxBackup {
		return errors.New("too large to be backed up")
	}
	if err := rewind(b.tmp); err != nil {
		return err
	}
	if err := b.tar.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: size, ModTime: time.Now()}); err != nil {
		return err
	}
	_, err = io.Copy(b.tar, b.tmp)
	return err
}

func rewind(f *os.File) error {
	_, err := f.Seek(0, io.SeekStart)
	return err
}

// Restored says what is in a backup that was laid ready.
type Restored struct {
	Users   int
	Removed int      // were being removed; the next start finishes that
	Missing []string // names of those without a file, see Backup
}

// Restore reads a backup, checks all of it and lays it ready for the next
// start. Until then, and after an error, nothing else has changed.
//
// It comes up cut off, because it brings back removed users. MCP logins in it
// are ended for good: one may have been ended since because it was stolen. So
// are waiting actions: one may have been approved since, and must not run twice.
func Restore(ctx context.Context, o Options, in io.Reader) (Restored, error) {
	dir := o.Dir
	tmp, err := os.MkdirTemp(dir, partialPrefix)
	if err != nil {
		return Restored{}, err
	}
	defer os.RemoveAll(tmp) // gone from there once it is ready
	ids, err := unpack(tmp, in)
	if err != nil {
		return Restored{}, err
	}
	o.Dir = tmp
	r, err := o.prepare(ctx, ids)
	if err != nil {
		return Restored{}, err
	}
	if err := errors.Join(syncDir(filepath.Join(tmp, usersDir)), syncDir(tmp)); err != nil {
		return Restored{}, err
	}

	ready, before := filepath.Join(dir, readyDir), tmp+"-replaced"
	err = os.Rename(ready, before) // one from earlier
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Restored{}, err
	}
	if err := os.Rename(tmp, ready); err != nil {
		_ = os.Rename(before, ready)
		return Restored{}, err
	}
	_ = os.RemoveAll(before) // else the next start does it
	return r, syncDir(dir)
}

// unpack writes the files of a backup to dir and returns whose they are. It
// takes nothing but what Backup writes.
func unpack(dir string, in io.Reader) (users []string, err error) {
	if err := os.Mkdir(filepath.Join(dir, usersDir), 0o700); err != nil {
		return nil, err
	}
	end := &zeros{r: in}
	seen, total := map[string]bool{}, int64(0)
	for tr := tar.NewReader(end); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, readError(err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		user := userFileName.FindStringSubmatch(name)
		if h.Typeflag != tar.TypeReg || name != sharedFile && user == nil {
			return nil, fmt.Errorf("%q does not belong in a backup", h.Name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s is in the backup twice", name)
		}
		seen[name] = true
		if total += h.Size; h.Size <= 0 || h.Size > maxFile || total > maxBackup {
			return nil, fmt.Errorf("%s in the backup has an impossible size", name)
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(name)), tr); err != nil {
			return nil, readError(err)
		}
		if user != nil {
			users = append(users, user[1])
		}
	}
	// A tar cut off between two files reads like a shorter one, except that it
	// lacks the two empty blocks at the end.
	if _, err := io.Copy(io.Discard, end); err != nil {
		return nil, err
	}
	if end.n < 1024 {
		return nil, readError(io.ErrUnexpectedEOF)
	}
	if !seen[sharedFile] {
		return nil, errors.New("there is no " + sharedFile + " in the backup")
	}
	return users, nil
}

func readError(err error) error {
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the backup is not complete: it ends too early")
	case errors.Is(err, tar.ErrHeader):
		return errors.New("this is not a backup made by \"eve-mcp backup\"")
	}
	return err
}

// zeros counts the zero bytes at the end of what was read so far.
type zeros struct {
	r io.Reader
	n int
}

func (z *zeros) Read(p []byte) (int, error) {
	n, err := z.r.Read(p)
	tail := n - len(bytes.TrimRight(p[:n], "\x00"))
	if tail < n {
		z.n = 0
	}
	z.n += tail
	return n, err
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// prepare checks the unpacked files in o.Dir, those of the users ids and the
// shared one, and makes them fit to start with.
func (o Options) prepare(ctx context.Context, ids []string) (r Restored, err error) {
	shared, err := OpenShared(o.Dir, o.Key)
	if err != nil {
		return r, inBackup(sharedFile, err)
	}
	defer func() { err = errors.Join(err, shared.Close()) }()
	if err := shared.Check(ctx); err != nil {
		return r, inBackup(sharedFile, err)
	}
	users, err := shared.ListUsers(ctx)
	if err != nil {
		return r, inBackup(sharedFile, err)
	}
	for _, id := range ids {
		name := usersDir + "/" + id + ".db"
		if !slices.ContainsFunc(users, func(u User) bool { return u.ID == id }) {
			return r, inBackup(name, errors.New("it belongs to no user"))
		}
		if err := o.checkUser(ctx, id); err != nil {
			return r, inBackup(name, err)
		}
	}
	admin := false
	for _, u := range users {
		has := slices.Contains(ids, u.ID)
		admin = admin || u.Admin && has
		if !u.Admin && u.DiscordID == o.AdminDiscordID {
			return r, errors.New("DISCORD_OWNER_ID belongs to a member in this backup, so the server would not start with it; set it to the admin's")
		}
		switch {
		case u.Removing:
			r.Removed++
		case has:
			r.Users++
		default: // they stay, and the next start says that their file cannot be used
			r.Missing = append(r.Missing, u.Name)
		}
	}
	if !admin {
		return r, errors.New("the admin's data is not in the backup")
	}
	return r, errors.Join(shared.SetCutOff(ctx, true), shared.DisconnectAll(ctx))
}

func inBackup(name string, err error) error { return fmt.Errorf("%s in the backup: %w", name, err) }

// checkUser checks a user's file and makes it fit to start with.
func (o Options) checkUser(ctx context.Context, id string) error {
	st, err := store.OpenUser(o.path(id), id, o.userKey(id))
	if err != nil {
		return err
	}
	return errors.Join(st.Check(ctx), st.VoidActions(ctx), st.Close())
}

// swapIn puts a backup that was laid ready in the place of the current files,
// which it keeps. Nothing may have a database open.
//
// It may be cut short anywhere: as long as a swapPrefix directory is there, the
// swap is not finished, and what is still in it says what is left to do. step
// is called before each change, for tests.
func swapIn(dir string, now time.Time, log *slog.Logger, step func() error) error {
	partial, err := filepath.Glob(filepath.Join(dir, partialPrefix+"*"))
	if err != nil {
		return err
	}
	for _, p := range partial {
		if err := os.RemoveAll(p); err != nil {
			log.Warn("the rest of an unfinished restore was not deleted", "err", err)
		}
	}
	// One cut short goes first: a newer one may have been laid ready since.
	unfinished, err := filepath.Glob(filepath.Join(dir, swapPrefix+"*"))
	if err != nil {
		return err
	}
	for _, from := range unfinished {
		if err := finishSwap(dir, from, log, step); err != nil {
			return err
		}
	}
	ready := filepath.Join(dir, readyDir)
	if ok, err := exists(ready); err != nil || !ok {
		return err
	}
	at := now.UTC()
	for {
		taken, err := exists(filepath.Join(dir, oldPrefix+at.Format(timeFormat)))
		if err != nil {
			return err
		}
		if !taken {
			break
		}
		at = at.Add(time.Second)
	}
	from := filepath.Join(dir, swapPrefix+at.Format(timeFormat))
	if err := move(ready, from, step); err != nil {
		return err
	}
	return finishSwap(dir, from, log, step)
}

func finishSwap(dir, from string, log *slog.Logger, step func() error) error {
	oldName := oldPrefix + strings.TrimPrefix(filepath.Base(from), swapPrefix)
	old := filepath.Join(dir, oldName)
	// The journal goes with its database: next to another one, SQLite would
	// undo that one's pages with it.
	for _, names := range [][]string{{sharedFile, sharedFile + "-journal"}, {usersDir}} {
		fresh := filepath.Join(from, names[0])
		if waiting, err := exists(fresh); err != nil {
			return err
		} else if !waiting {
			continue // in place already, so what is there is not old
		}
		for _, name := range names {
			if err := keep(filepath.Join(dir, name), old, step); err != nil {
				return err
			}
		}
		if err := move(fresh, filepath.Join(dir, names[0]), step); err != nil {
			return err
		}
	}
	if err := step(); err != nil {
		return err
	}
	if err := errors.Join(os.Remove(from), syncDir(dir)); err != nil {
		return err
	}
	log.Warn("a backup was restored; everybody is cut off until the admin lets them back in", "data_from_before", oldName)
	return nil
}

// keep moves a file or directory, if it is there, into the directory old.
func keep(path, old string, step func() error) error {
	if ok, err := exists(path); err != nil || !ok {
		return err
	}
	if err := os.MkdirAll(old, 0o700); err != nil {
		return err
	}
	to := filepath.Join(old, filepath.Base(path))
	if taken, err := exists(to); err != nil {
		return err
	} else if taken { // never overwrite what may be the only copy
		return fmt.Errorf("restore: %s is there already; move it away and start again", to)
	}
	return move(path, to, step)
}

// move renames and makes sure that it lasts.
func move(from, to string, step func() error) error {
	if err := step(); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return errors.Join(syncDir(filepath.Dir(to)), syncDir(filepath.Dir(from)))
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// syncDir makes renames in dir last through a power cut. Windows, where the
// server is only developed, has no such thing.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
