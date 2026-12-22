package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A backup of the running server, a restore into it, and the restart.
func TestBackupAndRestore_WhileServing(t *testing.T) {
	eve := newEVE(t)
	e := env(t)
	s := start(t, e, eve.options)
	admin := s.browser(owner)
	admin.addAnna()
	member := s.browser(anna)
	member.addCharacter("code.8")
	token := member.newToken()

	var tar, said bytes.Buffer
	if err := backup(t.Context(), nil, s.getenv, &tar); err != nil {
		t.Fatal(err)
	}
	if err := restore(t.Context(), nil, s.getenv, &tar, &said); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 users", "docker restart -t 45 eve-mcp-app"} {
		if !strings.Contains(said.String(), want) {
			t.Errorf("%q is missing in: %s", want, said.String())
		}
	}
	if code, _ := s.mcp(token); code != 200 {
		t.Errorf("before the restart: %d", code)
	}
	s.stop()

	var log bytes.Buffer
	o := eve.options
	o.logTo = &log
	s = start(t, e, o)
	if code, _ := s.mcp(token); code != 401 {
		t.Errorf("an old login: %d", code)
	}
	admin = s.browser(owner)
	if _, body := admin.get("/admin"); !strings.Contains(body, "Let everyone back in") || !strings.Contains(body, "Anna") {
		t.Error("not cut off, or Anna is missing")
	}
	if r, _ := admin.post("/admin/let-in", nil); r.StatusCode != 303 {
		t.Errorf("let in: %d", r.StatusCode)
	}
	member = s.browser(anna)
	if _, body := member.get("/"); !strings.Contains(body, "Abe") {
		t.Error("Anna's character is missing")
	}
	if code, _ := s.mcp(token); code != 401 {
		t.Errorf("an old login after letting everyone in: %d", code)
	}
	s.stop()
	if !strings.Contains(log.String(), "a backup was restored") || strings.Contains(log.String(), "Anna") {
		t.Errorf("log: %s", log.String())
	}
}

func TestBackupAndRestore_Usage(t *testing.T) {
	e := env(t)
	getenv := func(k string) string { return e[k] }
	var out bytes.Buffer
	if err := backup(t.Context(), []string{"x"}, getenv, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Error(err)
	}
	if err := restore(t.Context(), []string{"x"}, getenv, &out, io.Discard); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Error(err)
	}
	if err := restore(t.Context(), nil, getenv, strings.NewReader("junk"), &out); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Error(err)
	}
	// The null device is of the same kind as a terminal.
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if err := backup(t.Context(), nil, getenv, null); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Error(err)
	}
	if err := restore(t.Context(), nil, getenv, null, &out); err == nil || !strings.Contains(err.Error(), "docker exec -i") {
		t.Error(err)
	}
	if out.Len() > 0 {
		t.Errorf("written: %q", out.String())
	}
	if l, _ := filepath.Glob(filepath.Join(e["DATA_DIR"], "*")); len(l) > 0 {
		t.Errorf("left behind: %v", l)
	}
}
