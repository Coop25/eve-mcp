// Package mcpserver serves the MCP tools over Streamable HTTP, behind the
// request limits, authentication, lockout and audit log of docs/security.
package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/jwtverify"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	maxBodyBytes = 1 << 20
	// callTimeout ends a call before the HTTP server's write timeout does.
	callTimeout = 45 * time.Second
	// publicLocationSetting, in a user's own settings, serves them Location tools.
	publicLocationSetting = "public_location"
)

// Fresher brings one endpoint's data up to date when its cache has expired.
type Fresher interface {
	EnsureFresh(ctx context.Context, sp *accounts.Space, charID int64, endpoint string) error
}

// refresher is a Fresher for one user.
type refresher interface {
	EnsureFresh(ctx context.Context, charID int64, endpoint string) error
}

type userFresher struct {
	f  Fresher
	sp *accounts.Space
}

func (u userFresher) EnsureFresh(ctx context.Context, charID int64, endpoint string) error {
	return u.f.EnsureFresh(ctx, u.sp, charID, endpoint)
}

// RefData is EVE's reference data, the same for everybody.
type RefData interface {
	RefBuild(ctx context.Context) (string, error)
	TypeByName(ctx context.Context, name string) (store.RefType, bool, error)
	TypeByID(ctx context.Context, id int32) (store.RefType, bool, error)
	TypeNames(ctx context.Context, ids []int32) (map[int32]string, error)
	GroupNameOfSkills(ctx context.Context) (map[int32]string, error)
	RefSkills(ctx context.Context) (map[int32]store.RefSkill, error)
}

// Exposure decides whether a tool is served (SEC-20).
type Exposure int

// The zero value is Private, so a tool nobody reviewed is never served.
const (
	Private  Exposure = iota
	Public            // served
	Location          // served only to a user with the public_location setting on
)

// buildServer offers the tools that may be served.
func buildServer(tools []tool, location bool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "eve-mcp", Version: config.Version}, nil)
	srv.AddReceivingMiddleware(recordCalls)
	for _, t := range tools {
		if t.exposure == Public || (t.exposure == Location && location) {
			t.add(srv)
		}
	}
	return srv
}

// Security is what Handler checks and records requests with.
type Security struct {
	Access       *security.AccessVerifier
	Users        *accounts.Registry
	Lockout      *security.Lockout
	UserLockouts *security.UserLockouts
	Bans         *security.Bans
	Alerts       *security.Alerter // may be nil
	Audit        *security.Audit
	Log          *slog.Logger
	Now          func() time.Time
}

type handler struct {
	Security
	mcp     http.Handler
	timeout time.Duration
}

type spaceKey struct{}

// Handler serves each user the tools over their own data at /mcp, inside
// PublicMux. In order: lockout (SEC-13), request limits (SEC-15), Access JWT
// (SEC-10), the user it names, their lockout, their MCP token (SEC-11),
// whether they are stopped, the call itself, whether they are stopped by now,
// audit log (SEC-16).
func Handler(ref RefData, f Fresher, sec Security) http.Handler {
	return newHandler(func(sp *accounts.Space) []tool {
		return (&deps{st: sp.Store, ref: ref, fresh: userFresher{f, sp}, now: sec.Now, log: sec.Log}).tools()
	}, sec)
}

func newHandler(tools func(*accounts.Space) []tool, sec Security) *handler {
	if sec.Access == nil || sec.Users == nil || sec.Lockout == nil || sec.UserLockouts == nil || sec.Bans == nil {
		panic("mcpserver: Access verification, users, bans and lockouts are not optional")
	}
	// The server is built for the user of each request; a nil one is refused.
	forUser := func(r *http.Request) *mcp.Server {
		sp, _ := r.Context().Value(spaceKey{}).(*accounts.Space)
		if sp == nil {
			return nil
		}
		v, _, err := sp.Store.GetSetting(r.Context(), publicLocationSetting)
		return buildServer(tools(sp), err == nil && v == "true")
	}
	return &handler{Security: sec, timeout: callTimeout,
		mcp: mcp.NewStreamableHTTPHandler(forUser, &mcp.StreamableHTTPOptions{
			// No sessions: every request stands on its own credentials.
			Stateless:    true,
			JSONResponse: true,
			// cloudflared forwards a public Host name to loopback,
			// which this protection refuses. The Access JWT, the bearer
			// token and the Origin ban stand in for it.
			DisableLocalhostProtection:   true,
			PropagateRequestCancellation: true,
		})}
}

// PublicMux is the whole public listener: /mcp and nothing else (SEC-02), and
// nothing at all for banned addresses (SEC-17) and other countries (SEC-18).
func PublicMux(mcpHandler http.Handler, sec Security) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, country := security.Source(r)
		verdict, err := sec.Bans.Admit(r.Context(), ip, country)
		if err != nil {
			sec.Log.Error("ban list not checked", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if verdict == security.NewlyBanned { // later requests leave no row, or they could fill the log
			e := security.AuditEntry{At: sec.Now(), Listener: security.ListenerPublic, SourceIP: ip.String(), Country: country, Outcome: "banned_country"}
			if err := sec.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
				sec.Log.Error("audit log write failed", "err", err)
			}
		}
		if verdict != security.Admitted {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if refuseLocked(w, sec.Lockout) {
			return
		}
		if r.URL.Path != "/mcp" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
}

func refuseLocked(w http.ResponseWriter, l *security.Lockout) bool {
	locked, _ := l.Locked()
	if locked {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}
	return locked
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if refuseLocked(w, h.Lockout) || !limitRequest(w, r) {
		return
	}

	entry := security.AuditEntry{At: h.Now(), Listener: security.ListenerPublic}
	entry.SourceIP, entry.Country = sourceText(r)
	deny := func(outcome string, status int) {
		entry.Outcome = outcome
		h.deny(w, r, entry, status)
	}
	broken := func(what string, err error) {
		h.Log.Error(what, "err", err)
		deny("error", http.StatusInternalServerError)
	}
	id, err := h.Access.Verify(r.Context(), r)
	if errors.Is(err, jwtverify.ErrKeysUnavailable) {
		// Nobody was found out: an outage must not lock me out.
		h.Log.Error("Access JWT not checked", "err", err)
		deny("denied_access_unchecked", http.StatusForbidden)
		return
	} else if err != nil {
		// An address that gets itself banned does not lock everybody too:
		// that is for failures spread over several.
		if !h.failed(r) {
			h.Lockout.Fail()
		}
		deny("denied_access", http.StatusForbidden)
		return
	}
	entry.AccessName = id.Name
	u, ok, err := h.Users.ByClient(r.Context(), id.Name)
	if err != nil {
		broken("find the user of an Access token", err)
		return
	} else if !ok {
		// Cloudflare still accepts the token, such as a removed user's.
		h.Alerts.Notify("unknown_service_token", map[string]string{"client_id": id.Name, "source_ip": entry.SourceIP})
		h.failed(r)
		deny("denied_unknown_user", http.StatusForbidden)
		return
	}
	entry.UserID = u.ID
	if locked, _ := h.UserLockouts.Locked(u.ID); locked {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if !accounts.TokenMatches(u, bearer(r)) {
		// Access let this caller in, so it holds the user's service token.
		h.Alerts.Notify("wrong_bearer", map[string]string{"user": u.Name, "source_ip": entry.SourceIP, "country": entry.Country})
		if !h.failed(r) {
			h.UserLockouts.Fail(u.ID)
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		deny("denied_bearer", http.StatusUnauthorized)
		return
	}
	if ok, err := h.Users.MayUseMCP(r.Context(), u); err != nil {
		broken("check whether a user is stopped", err)
		return
	} else if !ok { // no failure: a client that keeps trying is not an attacker
		deny("denied_stopped", http.StatusForbidden)
		return
	}
	sp, err := h.Users.Space(r.Context(), u.ID)
	if err != nil {
		broken("open a user's database", err)
		return
	}
	ip, _ := security.Source(r)
	h.Bans.Succeeded(ip)
	if err := h.Users.Shared().TouchMCP(r.Context(), u.ID, entry.At); err != nil {
		h.Log.Warn("last use not noted", "err", err)
	}
	h.serve(w, r, sp, entry)
}

// failed counts a failed sign-in against its address and reports whether that
// is now banned.
func (h *handler) failed(r *http.Request) (banned bool) {
	ip, country := security.Source(r)
	banned, err := h.Bans.Fail(r.Context(), ip, country)
	if err != nil {
		h.Log.Error("ban not stored", "err", err)
	}
	return banned && err == nil
}

// stopped reports whether a user has lost access since the request came in.
func (h *handler) stopped(ctx context.Context, userID string) bool {
	u, ok, err := h.Users.Get(ctx, userID)
	if err != nil || !ok {
		return true
	}
	ok, err = h.Users.MayUseMCP(ctx, u)
	return err != nil || !ok
}

// limitRequest applies SEC-15 and leaves the whole body in memory.
func limitRequest(w http.ResponseWriter, r *http.Request) bool {
	if len(r.Header.Values("Origin")) > 0 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}

// sourceText is security.Source as the audit log stores it.
func sourceText(r *http.Request) (ip, country string) {
	a, country := security.Source(r)
	if a.IsValid() {
		ip = a.String()
	}
	return ip, country
}

// bearer is the request's MCP token, "" unless there is exactly one.
func bearer(r *http.Request) string {
	v := r.Header.Values("Authorization")
	if len(v) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(v[0], "Bearer ")
	if !ok {
		return ""
	}
	return token
}

func (h *handler) deny(w http.ResponseWriter, r *http.Request, e security.AuditEntry, status int) {
	if err := h.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
		h.Log.Error("audit log write failed", "err", err)
	}
	http.Error(w, strings.ToLower(http.StatusText(status)), status)
}

// serve runs an authenticated request on its user's data. The response is held back until its
// audit entries are stored; without them the caller gets no data.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, sp *accounts.Space, e security.AuditEntry) {
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	ctx, release := sp.Bind(ctx)
	defer release()
	rec := &recorder{}
	buf := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	h.mcp.ServeHTTP(buf, r.WithContext(context.WithValue(context.WithValue(ctx, recorderKey{}, rec), spaceKey{}, sp)))

	calls := rec.take()
	switch {
	case h.stopped(context.WithoutCancel(ctx), sp.UserID()):
		buf = &bufferedResponse{header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, status: http.StatusForbidden}
		buf.body.WriteString("forbidden\n")
		if len(calls) == 0 {
			calls = []recordedCall{{}}
		}
		for i := range calls {
			calls[i].outcome = "denied_stopped"
		}
	case ctx.Err() != nil:
		// The SDK answers an abandoned call with an empty 200.
		buf = &bufferedResponse{header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, status: http.StatusGatewayTimeout}
		buf.body.WriteString("error: the call took too long; try again\n")
		if len(calls) == 0 {
			calls = []recordedCall{{}}
		}
		for i := range calls {
			calls[i].outcome = "timeout"
		}
	case len(calls) == 0 && r.Method == http.MethodPost && buf.status != http.StatusAccepted: // 202 answers a notification
		calls = []recordedCall{{outcome: "rejected"}}
		if buf.status >= 400 {
			calls[0].outcome = "http_" + strconv.Itoa(buf.status)
		}
	}
	for _, c := range calls {
		e.Tool, e.Args, e.Outcome, e.ResponseBytes = c.tool, c.args, c.outcome, buf.body.Len()
		if err := h.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
			h.Log.Error("audit log write failed; response withheld", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	for k, v := range buf.header {
		w.Header()[k] = v
	}
	w.WriteHeader(buf.status)
	_, _ = buf.body.WriteTo(w)
}

type bufferedResponse struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if !b.wrote {
		b.status, b.wrote = status, true
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.wrote = true
	return b.body.Write(p)
}

// Flush does nothing: the response goes out once it is audited.
func (b *bufferedResponse) Flush() {}

// recorder collects what the SDK dispatched during one HTTP request, so the
// audit log shows what actually ran rather than a second reading of the body.
type recorder struct {
	mu    sync.Mutex
	calls []recordedCall
}

type recordedCall struct{ tool, args, outcome string }

type recorderKey struct{}

func (r *recorder) take() []recordedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *recorder) start(c recordedCall) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
	return len(r.calls) - 1
}

func (r *recorder) finish(i int, outcome string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[i].outcome = outcome
}

func recordCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		handle := next
		if method == "subscriptions/listen" {
			// Nothing here ever changes under a client, and responses are
			// not streamed.
			handle = func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return nil, errors.New("subscriptions are not supported")
			}
		}
		rec, ok := ctx.Value(recorderKey{}).(*recorder)
		if !ok || strings.HasPrefix(method, "notifications/") {
			return handle(ctx, method, req)
		}
		c := recordedCall{tool: "(" + method + ")", outcome: "unfinished"}
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
			c.tool, c.args = security.Sanitize(call.Params.Name), string(call.Params.Arguments)
		}
		i := rec.start(c)
		res, err := handle(ctx, method, req)
		outcome := "ok"
		if r, ok := res.(*mcp.CallToolResult); ok && r != nil && r.IsError {
			outcome = "tool_error"
		}
		if err != nil {
			outcome = "error"
		}
		rec.finish(i, outcome)
		return res, err
	}
}
