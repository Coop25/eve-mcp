package security

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

const redacted = "[redacted]"

// secretWords mark an attribute, field or header name as secret.
var secretWords = []string{"token", "secret", "authorization", "code", "cookie", "assertion", "password", "key", "cf-access", "webhook"}

func secretKey(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(name, w) })
}

var secretValues = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), redacted},
	{regexp.MustCompile(`\b[0-9A-Fa-f]{64}\b`), redacted},
	{regexp.MustCompile(`\beve-(?:access|refresh|code)\.[A-Za-z0-9_-]+`), redacted},
	{regexp.MustCompile(`(?i)\b(bearer)\s+[^\s"',]+`), "$1 " + redacted},
	{regexp.MustCompile(`(?i)(/api/webhooks/)[^\s"']+`), "${1}" + redacted},
	{regexp.MustCompile(`(?i)([?&](?:code|state|access_token|refresh_token|client_secret|token)=)[^&\s"']+`), "${1}" + redacted},
}

// Redact replaces anything in s that looks like a credential.
func Redact(s string) string {
	for _, v := range secretValues {
		s = v.re.ReplaceAllString(s, v.with)
	}
	return s
}

// characterIDs are how errors and addresses name characters.
var characterIDs = regexp.MustCompile(`(?i)(characters?(?:[ /]|:eve:))[0-9]+`)

// logText is Redact, without the characters people have: the admin reads the
// log, and is not to know (SEC-73).
func logText(s string) string { return characterIDs.ReplaceAllString(Redact(s), "${1}"+redacted) }

// NewLogger builds the only logger the program uses: JSON lines with secrets
// removed by attribute name and by value (SEC-40).
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr}))
}

func redactAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
		return a
	}
	if secretKey(a.Key) || a.Key == "character" || slices.ContainsFunc(groups, secretKey) {
		return slog.String(a.Key, redacted)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, logText(a.Value.String()))
	case slog.KindAny:
		return slog.Any(a.Key, redactAny(a.Value.Any()))
	}
	return a
}

// redactAny turns a value into its text or JSON form with secrets removed.
func redactAny(v any) any {
	switch v := v.(type) {
	case error:
		return logText(v.Error())
	case fmt.Stringer:
		return logText(v.String())
	}
	b, err := json.Marshal(v)
	if err != nil {
		return logText(fmt.Sprint(v))
	}
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		return redacted
	}
	return redactTree(tree)
}

func redactTree(v any) any {
	switch v := v.(type) {
	case string:
		return logText(v)
	case []any:
		for i := range v {
			v[i] = redactTree(v[i])
		}
	case map[string]any:
		for k := range v {
			if secretKey(k) {
				v[k] = redacted
			} else {
				v[k] = redactTree(v[k])
			}
		}
	}
	return v
}
