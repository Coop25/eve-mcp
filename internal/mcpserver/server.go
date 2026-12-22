// Package mcpserver serves the MCP tools over Streamable HTTP, behind the
// request limits, authentication, lockout and audit log of docs/security.
package mcpserver

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/jwtverify"
	"github.com/Coop25/eve-mcp/internal/netguard"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	maxBodyBytes = 1 << 20
	// callTimeout ends a call before the HTTP server's write timeout does.
	callTimeout = 45 * time.Second
	// publicLocationSetting promotes Location tools to the public listener.
	publicLocationSetting = "public_location"
	tokenSetting          = "mcp_token"
)

// Fresher brings one endpoint's data up to date when its cache has expired.
type Fresher interface {
	EnsureFresh(ctx context.Context, charID int64, endpoint string) error
}

// Exposure decides which listeners offer a tool (SEC-20).
type Exposure int

// The zero value is LANOnly, so a tool nobody reviewed is never public.
const (
	LANOnly  Exposure = iota
	Public            // both listeners
	Location          // like LANOnly, unless the public_location setting is on
)

// buildServer offers every tool, or with public only those the public
// listener may offer.
func buildServer(tools []tool, public, location bool) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "eve-mcp", Version: config.Version}, nil)
	srv.AddReceivingMiddleware(recordCalls)
	for _, t := range tools {
		if !public || t.exposure == Public || (t.exposure == Location && location) {
			t.add(srv)
		}
	}
	return srv
}

// Security is what Handler checks and records requests with.
type Security struct {
	Access  *security.AccessVerifier // nil on the panel listener
	Lockout *security.Lockout        // nil on the panel listener
	Bans    *security.Bans           // nil on the panel listener
	Alerts  *security.Alerter        // may be nil
	Audit   *security.Audit
	Log     *slog.Logger
	Now     func() time.Time
}

type handler struct {
	Security
	st       *store.Store
	mcp      http.Handler
	listener string
	timeout  time.Duration
}

// Handler serves the tools of one listener at /mcp. In order: lockout
// (SEC-13), request limits (SEC-15), Access JWT on the public listener
// (SEC-10), bearer token (SEC-11), the call itself, audit log (SEC-16). The
// public_location setting is read here, once.
func Handler(st *store.Store, f Fresher, sec Security, listener string) http.Handler {
	location := false
	if v, ok, err := st.GetSetting(context.Background(), publicLocationSetting); err == nil && ok {
		location = v == "true"
	}
	d := &deps{st: st, fresh: f, now: sec.Now, log: sec.Log}
	return newHandler(st, d.tools(), location, sec, listener)
}

// newHandler offers LAN-only tools on the panel listener and nowhere else
// (SEC-20): the listener that decides the checks also decides the tools.
func newHandler(st *store.Store, tools []tool, location bool, sec Security, listener string) *handler {
	switch {
	case listener == security.ListenerPublic && sec.Access != nil && sec.Lockout != nil && sec.Bans != nil:
	case listener == security.ListenerPanel && sec.Access == nil && sec.Lockout == nil && sec.Bans == nil:
	default:
		panic("mcpserver: Access verification, bans and the lockout belong to the public listener, and to it alone")
	}
	srv := buildServer(tools, listener != security.ListenerPanel, location)
	return &handler{Security: sec, st: st, listener: listener, timeout: callTimeout,
		mcp: mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
			// No sessions: every request stands on its own credentials.
			Stateless:    true,
			JSONResponse: true,
			// Caddy and cloudflared forward a public Host name to loopback,
			// which this protection refuses. The panel's Host check, the
			// Access JWT, the bearer token and the Origin ban stand in for it.
			DisableLocalhostProtection:   true,
			PropagateRequestCancellation: true,
		})}
}

// PublicMux is the whole public listener: /mcp and nothing else (SEC-02), and
// nothing at all for banned addresses (SEC-17) and other countries (SEC-18).
func PublicMux(mcpHandler http.Handler, sec Security) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, country := cloudflareSource(r)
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
	if l == nil {
		return false
	}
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

	entry := security.AuditEntry{At: h.Now(), Listener: h.listener}
	entry.SourceIP, entry.Country = h.source(r)
	if h.Access != nil {
		id, err := h.Access.Verify(r.Context(), r)
		if err != nil {
			if errors.Is(err, jwtverify.ErrKeysUnavailable) {
				// Nobody was found out: an outage must not lock me out.
				h.Log.Error("Access JWT not checked", "err", err)
				entry.Outcome = "denied_access_unchecked"
			} else {
				h.failed(r)
				entry.Outcome = "denied_access"
			}
			h.deny(w, r, entry, http.StatusForbidden)
			return
		}
		entry.AccessName = id.CommonName
	}
	if ok, err := h.bearerOK(r); err != nil {
		h.Log.Error("read MCP bearer", "err", err)
		entry.Outcome = "error"
		h.deny(w, r, entry, http.StatusInternalServerError)
		return
	} else if !ok {
		if h.Access != nil {
			// Access let this caller in, so it holds the service token.
			h.Alerts.Notify("wrong_bearer", map[string]string{"source_ip": entry.SourceIP, "country": entry.Country})
			h.failed(r)
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		entry.Outcome = "denied_bearer"
		h.deny(w, r, entry, http.StatusUnauthorized)
		return
	}
	if h.Bans != nil {
		ip, _ := cloudflareSource(r)
		h.Bans.Succeeded(ip)
	}
	h.serve(w, r, entry)
}

// failed counts a failed sign-in. An address that gets itself banned does not
// lock the listener too: that is for failures spread over several.
func (h *handler) failed(r *http.Request) {
	ip, country := cloudflareSource(r)
	banned, err := h.Bans.Fail(r.Context(), ip, country)
	if err != nil {
		h.Log.Error("ban not stored", "err", err)
	}
	if !banned || err != nil {
		h.Lockout.Fail()
	}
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

// source is where the request came from: Cloudflare's headers on the public
// listener, the address the IP guard resolved on the panel's.
func (h *handler) source(r *http.Request) (ip, country string) {
	if h.listener != security.ListenerPublic {
		if a, ok := netguard.FromContext(r.Context()); ok {
			ip = a.String()
		}
		return ip, ""
	}
	a, country := cloudflareSource(r)
	if a.IsValid() {
		ip = a.String()
	}
	return ip, country
}

// cloudflareSource is the client address and country Cloudflare put in the
// headers, each zero when missing or malformed.
func cloudflareSource(r *http.Request) (ip netip.Addr, country string) {
	if a, err := netip.ParseAddr(r.Header.Get("Cf-Connecting-Ip")); err == nil {
		ip = a.WithZone("")
	}
	if c := r.Header.Get("Cf-Ipcountry"); len(c) == 2 && isAlnum(c[0]) && isAlnum(c[1]) {
		country = strings.ToUpper(c)
	}
	return ip, country
}

func isAlnum(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// bearerOK compares the bearer token with the current setting, read on every
// request so that a rotation applies at once (SEC-12).
func (h *handler) bearerOK(r *http.Request) (bool, error) {
	want, _, err := h.st.GetSetting(r.Context(), tokenSetting)
	if err != nil {
		return false, err
	}
	v := r.Header.Values("Authorization")
	if want == "" || len(v) != 1 {
		return false, nil
	}
	got, ok := strings.CutPrefix(v[0], "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1, nil
}

func (h *handler) deny(w http.ResponseWriter, r *http.Request, e security.AuditEntry, status int) {
	if err := h.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
		h.Log.Error("audit log write failed", "err", err)
	}
	http.Error(w, strings.ToLower(http.StatusText(status)), status)
}

// serve runs an authenticated request. The response is held back until its
// audit entries are stored; without them the caller gets no data.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, e security.AuditEntry) {
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	rec := &recorder{}
	buf := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	h.mcp.ServeHTTP(buf, r.WithContext(context.WithValue(ctx, recorderKey{}, rec)))

	calls := rec.take()
	switch {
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
