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
	ListenerLocal  = "local" // the panel's local door
)

// AuditRetention is how long audit entries are kept.
const AuditRetention = 90 * 24 * time.Hour

const maxAuditArgs = 8 << 10

// AuditEntry is one MCP call or sensitive panel action.
type AuditEntry = store.AuditEntry

// Audit records every MCP call and sensitive panel action (SEC-16).
type Audit struct {
	st  *store.Shared
	now func() time.Time
}

// NewAudit builds an Audit.
func NewAudit(st *store.Shared) *Audit {
	return &Audit{st: st, now: time.Now}
}

// Record stores one entry.
func (a *Audit) Record(ctx context.Context, e AuditEntry) error {
	e.Args = Redact(e.Args)
	if len(e.Args) > maxAuditArgs {
		e.Args = strings.ToValidUTF8(e.Args[:maxAuditArgs], "")
	}
	return a.st.AddAudit(ctx, e)
}

// Recent returns the newest entries, newest first.
func (a *Audit) Recent(ctx context.Context, limit int) ([]AuditEntry, error) {
	return a.st.RecentAudit(ctx, limit)
}

// Find returns the newest entries f picks, newest first, after skip others.
func (a *Audit) Find(ctx context.Context, f store.AuditFilter, limit, skip int) ([]AuditEntry, error) {
	return a.st.FindAudit(ctx, f, limit, skip)
}

// Prune deletes entries older than olderThan.
func (a *Audit) Prune(ctx context.Context, olderThan time.Duration) error {
	return a.st.PruneAudit(ctx, a.now().Add(-olderThan))
}
