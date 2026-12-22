package security

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
)

const alertTimeout = 5 * time.Second

// Alerter posts security events to a Discord webhook (SEC-14).
type Alerter struct {
	url     string
	http    *http.Client
	log     *slog.Logger
	timeout time.Duration
}

// NewAlerter builds an Alerter; an empty URL turns alerts off.
func NewAlerter(webhookURL string, hc *http.Client, log *slog.Logger) *Alerter {
	if hc == nil {
		hc = &http.Client{}
	}
	return &Alerter{url: webhookURL, http: hc, log: log, timeout: alertTimeout}
}

// Send posts one alert and waits at most 5 s for it. Failures are logged, not
// returned. Fields are redacted like log attributes.
func (a *Alerter) Send(ctx context.Context, kind string, fields map[string]string) {
	if a == nil || a.url == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.timeout)
	defer cancel()
	if err := a.post(ctx, kind, fields); err != nil {
		a.log.Error("alert not delivered", "kind", kind, "err", err)
	}
}

func (a *Alerter) post(ctx context.Context, kind string, fields map[string]string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "**eve-mcp: %s**", kind)
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		v := redacted
		if !secretKey(k) {
			v = Sanitize(Redact(fields[k]))
		}
		fmt.Fprintf(&b, "\n%s: %s", k, v)
	}
	body, err := json.Marshal(map[string]any{
		"content":          b.String(),
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("ALERT_DISCORD_WEBHOOK is not a valid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", config.UserAgent())
	resp, err := a.http.Do(req)
	if err != nil {
		// The webhook URL is itself a credential and url.Error repeats it.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
