// Package mcpserver serves the MCP tools over Streamable HTTP, behind the
// request limits, authentication and audit log of docs/security.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/oauth"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	maxBodyBytes = 1 << 20
	// callTimeout ends a call before the HTTP server's write timeout does.
	callTimeout = 45 * time.Second
)

// ESI is what tools ask EVE through: *syncer.Worker, see there.
type ESI interface {
	EnsureFresh(ctx context.Context, sp *accounts.Space, charID int64, endpoint string) error
	Names(ctx context.Context, sp *accounts.Space, charID int64, ids []int64) (map[int64]store.Name, error)
	Call(ctx context.Context, sp *accounts.Space, charID int64, r syncer.Call) (esi.Meta, error)
	Public(ctx context.Context, method, path string, body, out any) (esi.Meta, error)
}

// Market is public market data.
type Market interface {
	Averages(ctx context.Context) (map[int32]float64, error)
	Jita(ctx context.Context, types []int32) (map[int32]market.Quote, error)
	Adjusted(ctx context.Context) (map[int32]float64, error)
	CostIndices(ctx context.Context) (map[int64]market.CostIndex, error)
	Orders(ctx context.Context, region int64, types []int32) (map[int32]market.Book, error)
	History(ctx context.Context, region int64, types []int32) (map[int32]market.History, error)
	Snapshot(ctx context.Context, region int64) (*market.Snapshot, error)
	Facilities(ctx context.Context) (map[int64]market.Facility, error)
}

// Intel is what goes on in space: *intel.Client.
type Intel interface {
	Threats(ctx context.Context, systems []int64) (map[int64]intel.Threat, error)
	Kills(ctx context.Context) (intel.Kills, error)
	Jumps(ctx context.Context) (intel.Jumps, error)
	Holes(ctx context.Context) (intel.Holes, error)
	Health() []intel.Health
}

// userESI is ESI for one user.
type userESI interface {
	EnsureFresh(ctx context.Context, charID int64, endpoint string) error
	Names(ctx context.Context, charID int64, ids []int64) (map[int64]store.Name, error)
	Call(ctx context.Context, charID int64, r syncer.Call) (esi.Meta, error)
	Public(ctx context.Context, method, path string, body, out any) (esi.Meta, error)
}

type boundESI struct {
	ESI
	sp  *accounts.Space
	lim *limits
	now func() time.Time
}

func (b boundESI) EnsureFresh(ctx context.Context, charID int64, endpoint string) error {
	return b.ESI.EnsureFresh(ctx, b.sp, charID, endpoint)
}

func (b boundESI) Names(ctx context.Context, charID int64, ids []int64) (map[int64]store.Name, error) {
	return b.ESI.Names(ctx, b.sp, charID, ids)
}

func (b boundESI) Call(ctx context.Context, charID int64, r syncer.Call) (esi.Meta, error) {
	if err := b.lim.mayAsk(b.sp.UserID(), b.now()); err != nil {
		return esi.Meta{}, err
	}
	m, err := b.ESI.Call(ctx, b.sp, charID, r)
	b.lim.asked(b.sp.UserID(), b.now(), err)
	return m, err
}

// RefData is EVE's reference data, the same for everybody.
type RefData interface {
	RefBuild(ctx context.Context) (string, error)
	TypeByName(ctx context.Context, name string) (store.RefType, bool, error)
	TypeByID(ctx context.Context, id int32) (store.RefType, bool, error)
	TypeNames(ctx context.Context, ids []int32) (map[int32]string, error)
	GroupNameOfSkills(ctx context.Context) (map[int32]string, error)
	RefSkills(ctx context.Context) (map[int32]store.RefSkill, error)
	ImplantBonuses(ctx context.Context, ids []int32) (map[int32]store.Attributes, error)
	Types(ctx context.Context, ids []int32) (map[int32]store.RefType, error)
	MadeBy(ctx context.Context, products []int32) (map[int32]store.RefBlueprint, error)
	Blueprints(ctx context.Context, ids []int32) (map[int32]store.RefBlueprint, error)
	ResearchSeconds(ctx context.Context, blueprints []int32) (map[int32][2]int64, error)
	Schematics(ctx context.Context) (map[int32]store.RefSchematic, error)
	SystemByName(ctx context.Context, name string) (store.RefSystem, bool, error)
	PlanetByName(ctx context.Context, text string) (system store.RefSystem, name string, checked, ok bool, err error)
	Systems(ctx context.Context, ids []int64) (map[int64]store.RefSystem, error)
	PlanetNames(ctx context.Context, ids []int64) (map[int64]string, error)
	MoonNames(ctx context.Context, ids []int64) (map[int64]string, error)
	RegionByName(ctx context.Context, name string) (store.RefRegion, bool, error)
	RegionByID(ctx context.Context, id int64) (store.RefRegion, bool, error)
	Stations(ctx context.Context, ids []int64) (map[int64]store.RefStation, error)
	StationsIn(ctx context.Context, systems []int64) ([]store.RefStation, error)
	StationsNamed(ctx context.Context, text string) ([]store.RefStation, error)
	Gates(ctx context.Context) (map[int64][]int64, error)
	Manufactured(ctx context.Context) (map[int32]store.RefBlueprint, error)
	Reacted(ctx context.Context) (map[int32]store.RefBlueprint, error)
	SystemsOf(ctx context.Context, region int64) ([]int64, error)
}

// Exposure decides whether a tool is served (SEC-20).
type Exposure int

// The zero value is Private, so a tool nobody reviewed is never served.
const (
	Private Exposure = iota
	Public           // served, when it needs an option to a user with a character that has it
)

// instructions are what clients tell their model about this server.
const instructions = "This server knows the user's own EVE Online characters. Use its tools instead of what you remember about EVE: " +
	"prices, skills and ship attributes change. The market tools answer for Jita unless told a place: when the user names a region, system or station, or says where they live, pass it on, " +
	"and say which place a price is for. For anything about how a ship or fit performs, call check_fit, and check every fit with it " +
	"before you recommend or save it. If it reports problems or missing skills, say so. Tell the user what a calculation leaves out when it matters. " +
	"To make a fit, ask what it is for and the budget if that isn't clear. Start from the empty ship, [Ship, draft], fill the slots that matter most for the purpose " +
	"with find_modules, then the others, one kind at a time, adding what you chose to the fit each time. Check the whole with check_fit, compare it with one or two others, " +
	"and show it with what it gives up. " +
	"Before anybody travels, hauls or mines somewhere, call check_threats or compare_routes; pass their doubts on, and never call a system or a way safe. " +
	"The user's goals are theirs: get_goals has them, set_goals stores them only when the user says so. Don't assume that somebody wants to pay for Omega with ISK. " +
	"Numbers about the future rest on the assumptions given with them; name those that matter. Nothing here sells, moves or trains anything: say what the user would have to do in the game."

// schemas keeps the JSON schemas of the tools' Go types, which are the same for
// everybody, because a server is built for each request.
var schemas = mcp.NewSchemaCache()

// buildServer offers the tools that may be served to somebody whose characters
// have these options.
func buildServer(tools []tool, options []string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "eve-mcp", Version: config.Version}, &mcp.ServerOptions{Instructions: instructions, SchemaCache: schemas,
		// The SDK would promise to tell when the tools change. Nothing can:
		// no request stays open, see recordCall.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		// Who asks decides which tools there are, so no proxy may keep the list
		// for others.
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.CacheScope = "private" }})
	o := &offer{Version: config.Version, Hint: offerHint, off: map[string][]string{}}
	srv.AddReceivingMiddleware(recordCalls(tools), o.pass)
	for _, t := range tools {
		switch {
		case t.exposure != Public:
		case len(t.options) == 0 || slices.ContainsFunc(t.options, func(o string) bool { return slices.Contains(options, o) }):
			t.add(srv)
			o.names = append(o.names, t.name)
		default:
			for _, option := range t.options {
				o.off[option] = append(o.off[option], t.name)
			}
		}
	}
	slices.Sort(o.names)
	o.Tools = len(o.names)
	return srv
}

// Security is what Handler checks and records requests with.
type Security struct {
	Users    *accounts.Registry
	Resource oauth.Resource // tells clients where to log in
	Bans     *security.Bans
	Audit    *security.Audit
	Log      *slog.Logger
	Now      func() time.Time
	Limits   *Limits // nil for its own
}

type handler struct {
	Security
	mcp     http.Handler
	timeout time.Duration
	limits  *limits
}

type spaceKey struct{}

// Handler serves each user the tools over their own data at /mcp, inside
// PublicMux. In order: request limits (SEC-15), the access token (SEC-11),
// whose it is and whether they are stopped, the call itself, whether they are
// stopped or disconnected by now, audit log (SEC-16).
func Handler(ref RefData, e ESI, m Market, f Fits, i Intel, sec Security) http.Handler {
	if sec.Limits == nil {
		sec.Limits = newLimits()
	}
	lim := sec.Limits
	return newHandler(func(sp *accounts.Space) []tool {
		return (&deps{st: sp.Store, ref: ref, esi: boundESI{e, sp, lim, sec.Now}, market: m, fits: f, intel: i, now: sec.Now, log: sec.Log}).tools()
	}, sec)
}

func newHandler(tools func(*accounts.Space) []tool, sec Security) *handler {
	if sec.Users == nil || sec.Bans == nil || sec.Resource.Header == "" {
		panic("mcpserver: users, bans and the login address are not optional")
	}
	if sec.Limits == nil {
		sec.Limits = newLimits()
	}
	// The server is built for the user of each request; a nil one is refused.
	forUser := func(r *http.Request) *mcp.Server {
		sp, _ := r.Context().Value(spaceKey{}).(*accounts.Space)
		if sp == nil {
			return nil
		}
		chars, err := sp.Store.ListCharacters(r.Context())
		if err != nil {
			sec.Log.Error("options not read", "err", err)
		}
		var options []string
		for _, c := range chars {
			options = append(options, c.Options...)
		}
		return buildServer(tools(sp), options)
	}
	return &handler{Security: sec, timeout: callTimeout, limits: sec.Limits,
		mcp: mcp.NewStreamableHTTPHandler(forUser, &mcp.StreamableHTTPOptions{
			// No sessions: every request stands on its own credentials.
			Stateless:    true,
			JSONResponse: true,
			// cloudflared forwards a public Host name to loopback,
			// which this protection refuses. The bearer token and the
			// Origin ban stand in for it.
			DisableLocalhostProtection:   true,
			PropagateRequestCancellation: true,
		})}
}

// PublicMux is the whole public listener: /mcp, the document that says where to
// log in for it, and nothing else (SEC-02); and nothing at all for banned addresses (SEC-17) and other countries (SEC-18).
func PublicMux(mcpHandler http.Handler, sec Security) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, country := security.Source(r)
		verdict, err := sec.Bans.AdmitProgram(r.Context(), ip, country)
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
		if r.URL.Path == sec.Resource.Path && r.Method == http.MethodGet {
			sec.Resource.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/mcp" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !allowed(w, r) {
		return
	}

	entry := security.AuditEntry{At: h.Now(), Listener: security.ListenerPublic}
	entry.SourceIP, entry.Country = sourceText(r)
	broken := func(what string, err error) {
		h.Log.Error(what, "err", err)
		entry.Outcome = "error"
		h.deny(w, r, entry, http.StatusInternalServerError)
	}
	token, ok := bearer(r)
	if !ok { // how every client begins, so no failure and nothing to record
		h.logIn(w, false)
		return
	}
	u, connID, err := h.Users.Caller(r.Context(), token)
	entry.UserID = u.ID
	switch {
	case errors.Is(err, accounts.ErrEnded): // once was good; clients try it again
		h.logIn(w, true)
		return
	case errors.Is(err, accounts.ErrForged):
		h.failed(r)
		w.Header().Set("WWW-Authenticate", h.Resource.Header+`, error="invalid_token"`)
		entry.Outcome = "denied_token"
		h.deny(w, r, entry, http.StatusUnauthorized)
		return
	case errors.Is(err, accounts.ErrStopped): // no failure: a client that keeps trying is not an attacker
		entry.Outcome = "denied_stopped"
		h.deny(w, r, entry, http.StatusForbidden)
		return
	case err != nil:
		broken("check an access token", err)
		return
	}
	// Only now: strangers could fill the memory with bodies.
	if !readBody(w, r) {
		return
	}
	sp, err := h.Users.Space(r.Context(), u.ID)
	if err != nil {
		broken("open a user's database", err)
		return
	}
	ip, _ := security.Source(r)
	h.Bans.Succeeded(ip)
	if err := h.Users.TouchMCP(r.Context(), u.ID, connID, clientName(r.UserAgent()), entry.At); err != nil {
		h.Log.Warn("last use not noted", "err", err)
	}
	h.serve(w, r, sp, connID, entry)
}

// logIn tells a client to log its user in, again when it had a token.
func (h *handler) logIn(w http.ResponseWriter, again bool) {
	v := h.Resource.Header
	if again {
		v += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", v)
	http.Error(w, "log in first", http.StatusUnauthorized)
}

// clientName is the program behind a User-Agent, for people to recognise.
func clientName(ua string) string {
	switch ua = strings.ToLower(ua); {
	case strings.HasPrefix(ua, "claude-code/"):
		return "Claude Code"
	case strings.HasPrefix(ua, "codex"):
		return "Codex"
	case strings.HasPrefix(ua, "openai-mcp"):
		return "ChatGPT"
	case strings.HasPrefix(ua, "claude-user"):
		return "Claude"
	}
	return "Another MCP client"
}

// failed counts a made-up token against its address.
func (h *handler) failed(r *http.Request) {
	ip, country := security.Source(r)
	if _, err := h.Bans.Fail(r.Context(), ip, country); err != nil {
		h.Log.Error("ban not stored", "err", err)
	}
}

// allowed applies SEC-15 to everything but the body.
func allowed(w http.ResponseWriter, r *http.Request) bool {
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
	return true
}

// readBody leaves the whole body in memory. It refuses several calls in one
// request, which only an old version of MCP had: each writes to the audit log.
func readBody(w http.ResponseWriter, r *http.Request) bool {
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
	if bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("[")) {
		http.Error(w, "one call at a time", http.StatusBadRequest)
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

// bearer is the request's token; ok is false when it has none.
func bearer(r *http.Request) (token string, ok bool) {
	v := r.Header.Values("Authorization")
	if len(v) == 0 {
		return "", false
	}
	if token, ok = strings.CutPrefix(v[0], "Bearer "); !ok || len(v) > 1 {
		return "", true // something, but no token of ours
	}
	return token, true
}

func (h *handler) deny(w http.ResponseWriter, r *http.Request, e security.AuditEntry, status int) {
	if err := h.Audit.Record(context.WithoutCancel(r.Context()), e); err != nil {
		h.Log.Error("audit log write failed", "err", err)
	}
	http.Error(w, strings.ToLower(http.StatusText(status)), status)
}

// serve runs an authenticated request on its user's data. The response is held back until its
// audit entries are stored; without them the caller gets no data.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, sp *accounts.Space, connID string, e security.AuditEntry) {
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	ctx, release := sp.Bind(ctx)
	defer release()
	rec := &recorder{}
	buf := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	var before, after []store.Character
	var err error
	if leave, ok := h.limits.enter(ctx, sp.UserID()); ok {
		func() {
			defer leave()
			if before, err = sp.Store.ListCharacters(ctx); err == nil {
				h.mcp.ServeHTTP(buf, r.WithContext(context.WithValue(context.WithValue(ctx, recorderKey{}, rec), spaceKey{}, sp)))
				after, err = sp.Store.ListCharacters(context.WithoutCancel(ctx))
			}
		}()
	}

	calls := rec.take()
	still, connErr := h.Users.Connected(context.WithoutCancel(ctx), sp.UserID(), connID)
	switch {
	case connErr != nil || !still:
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
	case err != nil || turnedOff(before, after):
		// What was read may be of an option that is off by now.
		buf = &bufferedResponse{header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, status: http.StatusConflict}
		buf.body.WriteString("error: a character or its options changed meanwhile; ask again\n")
		if len(calls) == 0 {
			calls = []recordedCall{{}}
		}
		for i := range calls {
			calls[i].outcome = "rejected"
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

// loggedArgs are a call's arguments as the audit log keeps them. What a program
// wants to write to somebody is not for the shared file: of a tool that acts, and
// of one that does not exist, such as a misspelt one, only the size is kept, and
// which action it was (SEC-16).
func loggedArgs(tools []tool, name string, args json.RawMessage) string {
	i := slices.IndexFunc(tools, func(t tool) bool { return t.name == name })
	if i >= 0 && tools[i].acts == nil {
		return string(args)
	}
	kept := map[string]any{"bytes": len(args)}
	if i >= 0 {
		var in struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(args, &in) == nil && slices.Contains(tools[i].acts.actions, in.Action) {
			kept["action"] = in.Action
		}
	}
	b, _ := json.Marshal(kept) // cannot fail
	return string(b)
}

// recordCalls notes each call for the audit log. tools are all there are, also
// those that are not served to this user.
func recordCalls(tools []tool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler { return recordCall(tools, next) }
}

func recordCall(tools []tool, next mcp.MethodHandler) mcp.MethodHandler {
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
			c.tool, c.args = security.Sanitize(call.Params.Name), loggedArgs(tools, call.Params.Name, call.Params.Arguments)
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
