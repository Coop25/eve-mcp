package security

import (
	"context"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

// Listener names in the audit log.
const (
	ListenerPanel  = "panel"
	ListenerPublic = "public"
)

// AuditRetention is how long audit entries are kept.
const AuditRetention = 90 * 24 * time.Hour

const maxAuditArgs = 8 << 10

// AuditEntry is one MCP call.
type AuditEntry = store.AuditEntry

// Audit records every MCP call (SEC-16).
type Audit struct {
	st     *store.Store
	alerts *Alerter
	now    func() time.Time
}

// NewAudit builds an Audit that sends new-country alerts through alerts.
func NewAudit(st *store.Store, alerts *Alerter) *Audit {
	return &Audit{st: st, alerts: alerts, now: time.Now}
}

// Record stores one entry. The first call that passed Cloudflare Access from
// a country not seen before raises an alert; without that check the country
// header could be forged.
func (a *Audit) Record(ctx context.Context, e AuditEntry) error {
	e.Args = Redact(e.Args)
	if len(e.Args) > maxAuditArgs {
		e.Args = strings.ToValidUTF8(e.Args[:maxAuditArgs], "")
	}
	if err := a.st.AddAudit(ctx, e); err != nil {
		return err
	}
	if e.Listener != ListenerPublic || e.AccessName == "" || e.Country == "" {
		return nil
	}
	added, err := a.st.AddSetting(ctx, "seen_country:"+e.Country, e.At.UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	if added {
		a.alerts.Send(ctx, "new_country", map[string]string{"country": e.Country, "source_ip": e.SourceIP})
	}
	return nil
}

// Recent returns the newest entries, newest first.
func (a *Audit) Recent(ctx context.Context, limit int) ([]AuditEntry, error) {
	return a.st.RecentAudit(ctx, limit)
}

// Prune deletes entries older than olderThan.
func (a *Audit) Prune(ctx context.Context, olderThan time.Duration) error {
	return a.st.PruneAudit(ctx, a.now().Add(-olderThan))
}
