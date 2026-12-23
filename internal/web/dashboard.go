package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/mcpserver"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Dashboards is *mcpserver.Dashboards, see there.
type Dashboards interface {
	Show(ctx context.Context, sp *accounts.Space, q mcpserver.DashboardQuery) (mcpserver.Dashboard, error)
	Find(ctx context.Context, sp *accounts.Space, chars []int64, text string) (found []mcpserver.DashboardPlace, more bool, err error)
	SetRoute(ctx context.Context, sp *accounts.Space, r mcpserver.Route) ([]mcpserver.RouteResult, error)
}

const (
	maxSearch = 100
	barHeight = 120
	barWidth  = 16
	// told is how long the next page may still tell what came of a route.
	told = time.Minute
)

// routesTold keeps what came of the form for the page that follows, by session.
type routesTold struct {
	mu sync.Mutex
	of map[string]routeTold
}

type routeTold struct {
	at      time.Time
	Results []mcpserver.RouteResult
	Typed   string  // to correct
	ticked  []int64 // nil when there was no form
	// Sought is what was looked for, and Found what has it in its name.
	Sought string
	Found  []mcpserver.DashboardPlace
	More   bool
}

func (t *routesTold) put(session string, now time.Time, l routeTold) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.of == nil {
		t.of = map[string]routeTold{}
	}
	for s, r := range t.of {
		if now.Sub(r.at) > told {
			delete(t.of, s)
		}
	}
	l.at = now
	t.of[session] = l
}

func (t *routesTold) take(session string, now time.Time) routeTold {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.of[session]
	delete(t.of, session)
	if now.Sub(r.at) > told {
		return routeTold{}
	}
	return r
}

// boardView is what of the dashboard is looked at, as in its address.
type boardView struct {
	Character int64
	Month     string
	Search    string
}

func (v boardView) path() string {
	q := url.Values{}
	if v.Character != 0 {
		q.Set("character", strconv.FormatInt(v.Character, 10))
	}
	if v.Month != "" {
		q.Set("month", v.Month)
	}
	if v.Search != "" {
		q.Set("q", v.Search)
	}
	if len(q) == 0 {
		return "/dashboard"
	}
	return "/dashboard?" + q.Encode()
}

// boardViewOf reads a view; ok is false when the character is no ID.
func boardViewOf(q url.Values) (v boardView, ok bool) {
	if c := q.Get("character"); c != "" {
		id, err := strconv.ParseInt(c, 10, 64)
		if err != nil || id <= 0 {
			return v, false
		}
		v.Character = id
	}
	if m := q.Get("month"); len(m) <= len("2006-01") {
		v.Month = m
	}
	v.Search = strings.TrimSpace(security.Sanitize(q.Get("q")))
	if r := []rune(v.Search); len(r) > maxSearch {
		v.Search = string(r[:maxSearch])
	}
	return v, true
}

type boardLink struct {
	To, Text string
	Here     bool
}

type boardMonth struct {
	mcpserver.DashboardMonth
	Link        boardLink
	Name, Short string
	In, Out     string // paths of the bars
}

type boardSender struct {
	mcpserver.DashboardCharacter
	Ticked bool
}

type dashboardData struct {
	mcpserver.Dashboard
	View      boardView
	Local     bool
	Clear     string // the view without the search
	Picks     []boardLink
	Bars      []boardMonth
	Top       float64 // of the bars' scale
	MonthName string
	Begins    bool // a month is marked as Partial
	Senders   []boardSender
	CanSend   bool
	Told      routeTold
}

func (s *userPages) dashboard(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	v, ok := boardViewOf(r.URL.Query())
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	b, err := s.boards.Show(ctx, sp, mcpserver.DashboardQuery{Character: v.Character, Month: v.Month, Search: v.Search})
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "show the dashboard", err)
		return
	}
	d := dashboardData{Dashboard: b, View: v, Local: s.local, Clear: boardView{Character: v.Character, Month: v.Month}.path(), Told: s.told.take(sessionOf(r), s.now())}
	ticked := func(id int64) bool {
		if d.Told.ticked != nil {
			return slices.Contains(d.Told.ticked, id)
		}
		return v.Character == 0 || v.Character == id
	}
	pick := func(id int64, name string) {
		d.Picks = append(d.Picks, boardLink{boardView{id, v.Month, v.Search}.path(), name, id == v.Character})
	}
	pick(0, "All characters")
	for _, c := range b.Characters {
		pick(c.ID, c.Name)
		can := c.Blocked == ""
		d.CanSend = d.CanSend || can && !s.local
		d.Senders = append(d.Senders, boardSender{c, can && ticked(c.ID)})
	}
	for _, m := range b.Months {
		d.Top = max(d.Top, m.Income, m.Spending)
	}
	d.Top = roundUp(d.Top)
	for _, m := range b.Months {
		t, err := time.Parse("2006-01", m.Key)
		if err != nil {
			s.fail(w, "read a month", err)
			return
		}
		bm := boardMonth{DashboardMonth: m, Name: t.Format("January 2006"), Short: t.Format("Jan"), In: bar(1, m.Income, d.Top), Out: bar(3+barWidth, m.Spending, d.Top)}
		bm.Link = boardLink{boardView{v.Character, m.Key, v.Search}.path(), bm.Name, m.Key == b.Month}
		if bm.Link.Here {
			d.MonthName = bm.Name
		}
		d.Begins = d.Begins || m.Partial
		d.Bars = append(d.Bars, bm)
	}
	s.render(w, r, "dashboard", "Dashboard", d)
}

// setRoute sends characters somewhere at once: it is the user's own click, on
// a page only they have. It goes on if the browser leaves.
func (s *userPages) setRoute(w http.ResponseWriter, r *http.Request, sp *accounts.Space) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f := r.PostForm
	v, ok := boardViewOf(url.Values{"character": f["view"], "month": f["month"], "q": f["q"]})
	if !ok {
		http.NotFound(w, r)
		return
	}
	to := mcpserver.Route{Characters: []int64{}, Destination: strings.TrimSpace(f.Get("destination")), Add: f.Get("do") == "add"}
	place, ways := f.Get("place"), 0
	if to.Destination != "" {
		ways++
	}
	for _, list := range []string{"found", "stored"} {
		if f.Get(list) != "" {
			ways++
		}
	}
	atItem := place != "" // the button of an item says all
	if !atItem {
		place = cmp.Or(f.Get("found"), f.Get("stored"))
	}
	if p := place; p != "" {
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		to.Place, to.Add = id, to.Add && !atItem
	}
	for _, c := range f["character"] {
		id, err := strconv.ParseInt(c, 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		to.Characters = append(to.Characters, id)
	}
	form := routeTold{Typed: to.Destination, ticked: to.Characters}
	again := func(note string) {
		s.told.put(sessionOf(r), s.now(), form)
		s.back(w, r, v.path()+"#send", note)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), actionTimeout)
	defer cancel()
	find := func() bool {
		var err error
		form.Sought = to.Destination
		if form.Found, form.More, err = s.boards.Find(ctx, sp, to.Characters, to.Destination); err != nil {
			s.fail(w, "find places", err)
			return false
		}
		if len(form.Found) > 0 {
			form.Typed = "" // one is to be chosen instead
		}
		return true
	}
	switch {
	case f.Get("do") == "find" && !atItem:
		if len([]rune(to.Destination)) < 3 {
			again("find_short")
		} else if find() {
			s.told.put(sessionOf(r), s.now(), form)
			http.Redirect(w, r, v.path()+"#send", http.StatusSeeOther)
		}
		return
	case len(to.Characters) == 0:
		again("route_nobody")
		return
	case !atItem && ways > 1:
		again("route_which")
		return
	case to.Place == 0 && to.Destination == "":
		again("route_nowhere")
		return
	}
	c := callerOf(r)
	if err := s.record.Record(ctx, security.AuditEntry{At: s.now(), UserID: who(r).ID, Listener: s.listener(), SourceIP: c.ip, Country: c.country,
		Tool: "(route_set)", Outcome: "requested"}); err != nil {
		s.fail(w, "audit a route", err)
		return
	}
	l, err := s.boards.SetRoute(ctx, sp, to)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "set a route", err)
		return
	}
	form.Results, form.Typed = l, ""
	sent := slices.ContainsFunc(l, func(o mcpserver.RouteResult) bool { return o.State != "" })
	if !sent && slices.ContainsFunc(l, func(o mcpserver.RouteResult) bool { return o.NoSuchPlace }) {
		form.Typed = to.Destination
		if !find() {
			return
		}
		if len(form.Found) > 0 {
			form.Results = nil
			again("route_choose")
			return
		}
		form.Sought = "" // the results say it
	}
	s.told.put(sessionOf(r), s.now(), form)
	http.Redirect(w, r, v.path(), http.StatusSeeOther)
}

// roundUp is the next 1, 2 or 5 with zeros.
func roundUp(v float64) float64 {
	if v <= 0 {
		return 0
	}
	p := math.Pow(10, math.Floor(math.Log10(v)))
	for _, n := range []float64{1, 2, 5} {
		if v <= n*p {
			return n * p
		}
	}
	return 10 * p
}

// bar is the path of a bar from the bottom, round at its top.
func bar(x int, v, top float64) string {
	if v <= 0 || top <= 0 {
		return ""
	}
	h := max(v/top*barHeight, 2)
	r := min(4, h)
	return fmt.Sprintf("M%d %dV%.1fq0 %.1f %.1f %.1fh%.1fq%.1f 0 %.1f %.1fV%dz", x, barHeight, barHeight-h+r, -r, r, -r, barWidth-2*r, r, r, r, barHeight)
}

// isk is an amount in the largest unit that fits, with three digits.
func isk(v float64) string {
	sign := ""
	if v < 0 {
		sign, v = "−", -v
	}
	units := []string{"", " thousand", " million", " billion", " trillion"}
	u := 0
	for ; u < len(units)-1 && v >= 999.5; u++ {
		v /= 1000
	}
	digits := 2
	switch {
	case v >= 99.95:
		digits = 0
	case v >= 9.995:
		digits = 1
	}
	s := strconv.FormatFloat(v, 'f', digits, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "0" {
		sign = ""
	}
	return sign + s + units[u]
}

// iskTag is isk with the whole amount on hovering.
func iskTag(v float64) template.HTML {
	return template.HTML(fmt.Sprintf(`<span title="%s ISK">%s</span>`, commas(int64(math.Round(v))), isk(v)))
}
