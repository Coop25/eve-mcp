package security

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestLog_RedactsKeysAndValues(t *testing.T) {
	const s = "plain-s3cr3t"
	cases := map[string]func(l *slog.Logger){
		"refresh_token":    func(l *slog.Logger) { l.Info("m", "refresh_token", s) },
		"Authorization":    func(l *slog.Logger) { l.Info("m", "Authorization", s) },
		"code":             func(l *slog.Logger) { l.Info("m", "code", s) },
		"cookie":           func(l *slog.Logger) { l.Info("m", "Set-Cookie", s) },
		"cf-access":        func(l *slog.Logger) { l.Info("m", "Cf-Access-Client-Id", s) },
		"non-string value": func(l *slog.Logger) { l.Info("m", "secret_key", []byte(s)) },
		"group key":        func(l *slog.Logger) { l.Info("m", slog.Group("token", "v", s)) },
		"with + group":     func(l *slog.Logger) { l.With("password", s).WithGroup("g").Info("m", "a", 1) },
		"in WithGroup":     func(l *slog.Logger) { l.WithGroup("secret").Info("m", "a", s) },
		"header map":       func(l *slog.Logger) { l.Info("m", "headers", http.Header{"Authorization": {s}}) },
		"struct": func(l *slog.Logger) {
			l.Info("m", "v", struct{ RefreshToken string }{s})
		},
		"bearer in message": func(l *slog.Logger) { l.Info("sent Bearer " + s) },
		"code in a URL":     func(l *slog.Logger) { l.Info("GET /callback?code=" + s + "&state=" + s) },
		"webhook URL": func(l *slog.Logger) {
			l.Info("m", "err", errors.New(`Post "https://discord.com/api/webhooks/123/`+s+`": EOF`))
		},
	}
	for name, log := range cases {
		var b bytes.Buffer
		log(NewLogger(&b, slog.LevelInfo))
		if strings.Contains(b.String(), s) || strings.Contains(b.String(), "cGxhaW4") || !strings.Contains(b.String(), "[redacted]") {
			t.Errorf("%s: %s", name, b.String())
		}
	}
	for _, v := range []string{fakeJWT, fakeHex, "eve-access." + strings.Repeat("aB-_", 16), "eve-refresh." + strings.Repeat("x", 64), "eve-code." + strings.Repeat("9", 64)} {
		var b bytes.Buffer
		l := NewLogger(&b, slog.LevelInfo)
		l.Info("plain "+v, "a", v, "err", errors.New("x "+v), slog.Group("g", "b", v))
		if strings.Contains(b.String(), v) || strings.Count(b.String(), "[redacted]") != 4 {
			t.Errorf("%s", b.String())
		}
	}
}

// Whoever reads the log is not told which characters people have.
func TestLog_NamesNoCharacter(t *testing.T) {
	var b bytes.Buffer
	l := NewLogger(&b, slog.LevelInfo)
	l.Info("sync: skills for character 90000007: x", "character", int64(90000007),
		"err", errors.New(`Get "https://esi.evetech.net/characters/90000007/skills/": EOF`), "sub", "CHARACTER:EVE:90000007")
	if strings.Contains(b.String(), "90000007") {
		t.Error(b.String())
	}
}

func TestLog_KeepsOrdinaryValues(t *testing.T) {
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).Info("sync failed", "attempt", 7, "err", errors.New("esi: HTTP 503"), "ips", []string{"192.168.1.20"})
	for _, want := range []string{`"msg":"sync failed"`, `"attempt":7`, "esi: HTTP 503", "192.168.1.20"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in %s", want, b.String())
		}
	}
}
