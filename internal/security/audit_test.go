package security

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

func newAudit(t *testing.T) (*Audit, *webhook) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := newWebhook(t)
	return NewAudit(st, NewAlerter(h.URL, nil, NewLogger(io.Discard, 0))), h
}

func record(t *testing.T, a *Audit, e AuditEntry) {
	t.Helper()
	if e.At.IsZero() {
		e.At = t0
	}
	if err := a.Record(ctx, e); err != nil {
		t.Fatal(err)
	}
}

func TestAudit_RecordAndRecent(t *testing.T) {
	a, _ := newAudit(t)
	first := AuditEntry{At: t0, Listener: "panel", SourceIP: "192.168.1.20", Tool: "get_skills", Outcome: "ok", Args: `{"character":"Zed"}`, ResponseBytes: 12}
	record(t, a, first)
	record(t, a, AuditEntry{Tool: "b", Outcome: "ok"})
	record(t, a, AuditEntry{Tool: "c", Outcome: "ok"})
	got, err := a.Recent(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Tool != "c" || got[1].Tool != "b" {
		t.Fatalf("%+v %v", got, err)
	}
	got, _ = a.Recent(ctx, 10)
	if len(got) != 3 || got[2] != first {
		t.Errorf("round trip: %+v", got)
	}
}

func TestAudit_ArgsRedactedAndCapped(t *testing.T) {
	a, _ := newAudit(t)
	record(t, a, AuditEntry{Tool: "x", Outcome: "ok", Args: `{"target":"` + fakeHex + `"}` + strings.Repeat("é", 20000)})
	got, _ := a.Recent(ctx, 1)
	if strings.Contains(got[0].Args, fakeHex) || len(got[0].Args) > 8<<10 || !strings.HasPrefix(got[0].Args, `{"target":"`) {
		t.Errorf("args (%d bytes) %.100s", len(got[0].Args), got[0].Args)
	}
}

func TestAudit_NewCountryAlertsOnce(t *testing.T) {
	a, h := newAudit(t)
	public := AuditEntry{Listener: ListenerPublic, AccessName: "abc.access", SourceIP: "1.2.3.4", Country: "NL", Outcome: "ok"}
	panel, denied := public, public
	panel.Listener, panel.Country = ListenerPanel, "DE"
	denied.AccessName, denied.Country = "", "FR"
	record(t, a, panel)
	record(t, a, denied)
	if len(h.got()) != 0 {
		t.Fatalf("panel or unverified call alerted: %v", h.got())
	}
	record(t, a, public)
	record(t, a, public)
	if got := h.got(); len(got) != 1 || !strings.Contains(got[0], "new_country") || !strings.Contains(got[0], "NL") {
		t.Fatalf("alerts %v", got)
	}
	a.now = func() time.Time { return t0.Add(100 * 24 * time.Hour) }
	if err := a.Prune(ctx, 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	record(t, a, public)
	if len(h.got()) != 1 {
		t.Error("a pruned log forgot a known country")
	}
}

func TestAudit_Prune(t *testing.T) {
	a, _ := newAudit(t)
	a.now = func() time.Time { return t0 }
	record(t, a, AuditEntry{At: t0.Add(-91 * 24 * time.Hour), Tool: "old", Outcome: "ok"})
	record(t, a, AuditEntry{At: t0.Add(-89 * 24 * time.Hour), Tool: "kept", Outcome: "ok"})
	if err := a.Prune(ctx, 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Recent(ctx, 10); len(got) != 1 || got[0].Tool != "kept" {
		t.Errorf("%+v", got)
	}
}
