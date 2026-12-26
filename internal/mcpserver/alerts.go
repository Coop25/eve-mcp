package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	alertsSetting  = "alerts"
	alertedSetting = "alerts_state"
	alertPoll      = 5 * time.Minute
	alertBudget    = time.Minute // for one user's check
	alertEvery     = 60          // minutes, unless the user chose
	alertCooldown  = 12          // hours, unless the user chose
	alertsKept     = 50
	alertMessages  = 5    // in one check; the rest waits for the next
	messageRunes   = 1900 // Discord takes 2000
	mostWatches    = 20
)

// alertKinds are what a user can be told about.
var alertKinds = []string{"skill_queue", "industry_jobs", "planets", "contracts", "market_orders", "losses", "wallet", "home_danger", "prices"}

// alertPrefs are a user's choices. Without Enabled nothing is checked.
type alertPrefs struct {
	Enabled   bool     `json:"enabled"`
	Kinds     []string `json:"kinds,omitempty"` // empty for all
	Every     int      `json:"every_minutes,omitempty"`
	Cooldown  int      `json:"cooldown_hours,omitempty"`
	QuietFrom string   `json:"quiet_from,omitempty"` // 15:04 in EVE time
	QuietTo   string   `json:"quiet_to,omitempty"`
	WalletMin float64  `json:"wallet_below,omitempty"`
	Prices    string   `json:"prices,omitempty"`
	Webhook   string   `json:"webhook,omitempty"` // a credential: never shown
}

type alertOut struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	Sent bool   `json:"sent_to_discord"`
	key  string
}

// alertState is what a user was told already.
type alertState struct {
	Checked time.Time            `json:"checked"`
	Told    map[string]time.Time `json:"told"`
	Recent  []alertOut           `json:"recent"` // the newest first
	Failed  string               `json:"failed,omitempty"`
}

func setting[T any](ctx context.Context, st *store.User, key string) (v T, err error) {
	text, ok, err := st.GetSetting(ctx, key)
	if err != nil || !ok {
		return v, err
	}
	return v, json.Unmarshal([]byte(text), &v)
}

func putSetting(ctx context.Context, st *store.User, key string, v any) error {
	text, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return st.SetSetting(ctx, key, string(text))
}

// editSetting changes a setting from what it is now, so that two changes at the
// same time both count. edit may run more than once.
func editSetting[T any](ctx context.Context, st *store.User, key string, edit func(*T) error) (v T, err error) {
	for range 10 {
		was, ok, err := st.GetSetting(ctx, key)
		if err != nil {
			return v, err
		}
		v = *new(T)
		if ok {
			if err := json.Unmarshal([]byte(was), &v); err != nil {
				return v, err
			}
		}
		if err := edit(&v); err != nil {
			return v, err
		}
		text, err := json.Marshal(v)
		if err != nil {
			return v, err
		}
		if done, err := st.SwapSetting(ctx, key, was, string(text)); done || err != nil {
			return v, err
		}
	}
	return v, userError("these settings are being changed by something else right now; try again")
}

func (d *deps) alertTools() []tool {
	return []tool{
		newTool("get_alerts", "Get my alert settings and what I was alerted about lately: skill queues, jobs, planets, contracts, orders, losses, wallet, danger in my home system and prices.",
			Public, guarded(d, "get_alerts", d.getAlerts)),
		newSettingTool("set_alerts", "Change what this server watches for me in the background and how it tells me: which kinds, how often, quiet hours, prices to watch, and a Discord webhook of my own. Off until I turn it on. What is not given stays as it is. It changes nothing in the game.",
			guarded(d, "set_alerts", d.setAlerts)),
	}
}

type setAlertsIn struct {
	Enabled   *bool    `json:"enabled,omitempty" jsonschema:"true to begin, false to stop"`
	Kinds     *string  `json:"kinds,omitempty" jsonschema:"separated by commas, or all: skill_queue, industry_jobs, planets, contracts, market_orders, losses, wallet, home_danger, prices"`
	Every     *int     `json:"every_minutes,omitempty" jsonschema:"how often to check, 15 to 1440, default 60"`
	Cooldown  *int     `json:"cooldown_hours,omitempty" jsonschema:"before the same thing is told again, 1 to 168, default 12"`
	Quiet     *string  `json:"quiet_hours,omitempty" jsonschema:"when to send nothing, in EVE time, such as 22:00-07:00; what is still true is told afterwards. Empty for none"`
	WalletMin *float64 `json:"wallet_below,omitempty" jsonschema:"tell me when all wallets together have less ISK; 0 for never"`
	Prices    *string  `json:"prices,omitempty" jsonschema:"prices in Jita to watch, separated by semicolons, such as: Tritanium < 4; PLEX > 6000000. Below means the lowest sell order, above the highest buy order. Empty for none"`
	Webhook   *string  `json:"discord_webhook,omitempty" jsonschema:"URL of a Discord webhook in a channel only I can read; empty to remove it. Without one, alerts are only kept for get_alerts"`
}

type alertsOut struct {
	Enabled    bool       `json:"enabled"`
	Kinds      []string   `json:"kinds"`
	Every      int        `json:"every_minutes"`
	Cooldown   int        `json:"cooldown_hours"`
	Quiet      string     `json:"quiet_hours,omitempty"`
	WalletMin  float64    `json:"wallet_below,omitempty"`
	Prices     string     `json:"prices,omitempty"`
	Discord    bool       `json:"sends_to_discord"`
	Checked    string     `json:"last_checked,omitempty"`
	LastFailed string     `json:"last_delivery_problem,omitempty"`
	Recent     []alertOut `json:"recent" jsonschema:"the newest first"`
}

func (d *deps) getAlerts(ctx context.Context, _ noIn) (alertsOut, error) {
	p, err := setting[alertPrefs](ctx, d.st, alertsSetting)
	if err != nil {
		return alertsOut{}, err
	}
	s, err := setting[alertState](ctx, d.st, alertedSetting)
	if err != nil {
		return alertsOut{}, err
	}
	out := alertsOut{Enabled: p.Enabled, Kinds: p.Kinds, Every: within(p.Every, alertEvery, 1440), Cooldown: within(p.Cooldown, alertCooldown, 168), WalletMin: p.WalletMin,
		Prices: p.Prices, Discord: p.Webhook != "", Checked: optionalTime(s.Checked), LastFailed: s.Failed, Recent: s.Recent}
	if len(out.Kinds) == 0 {
		out.Kinds = alertKinds
	}
	if p.QuietFrom != "" {
		out.Quiet = p.QuietFrom + "-" + p.QuietTo
	}
	if out.Recent == nil {
		out.Recent = []alertOut{}
	}
	return out, nil
}

var (
	quietHours  = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)\s*-\s*([01]\d|2[0-3]):([0-5]\d)$`)
	webhookPath = regexp.MustCompile(`^/api/(v\d+/)?webhooks/\d+/[\w-]+$`)
	priceWatch  = regexp.MustCompile(`^(.+?)\s*([<>])\s*([\d.,']+)$`)
)

// checkedWebhook takes only Discord's own addresses, so that nobody can make
// this server call something else (SEC-102).
func checkedWebhook(text string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !slices.Contains([]string{"discord.com", "discordapp.com"}, u.Host) || !webhookPath.MatchString(u.Path) {
		return "", userError("that is not a Discord webhook; it looks like https://discord.com/api/webhooks/ID/TOKEN")
	}
	return u.String(), nil
}

// watch is a price to look out for.
type watch struct {
	id    int32
	name  string
	below bool
	price float64
}

func (d *deps) watches(ctx context.Context, text string) (out []watch, err error) {
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '\n' }) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		m := priceWatch.FindStringSubmatch(line)
		if m == nil {
			return nil, userErrorf("prices: %q is not like Tritanium < 4", security.Sanitize(line))
		}
		price, err := strconv.ParseFloat(strings.NewReplacer(",", "", "'", "").Replace(m[3]), 64)
		if err != nil || price <= 0 {
			return nil, userErrorf("prices: %q is no price", security.Sanitize(m[3]))
		}
		t, ok, err := d.ref.TypeByName(ctx, m[1])
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, userErrorf("prices: there is no item %q", security.Sanitize(m[1]))
		}
		if out = append(out, watch{t.ID, security.Sanitize(t.Name), m[2] == "<", price}); len(out) > mostWatches {
			return nil, userErrorf("prices: at most %d", mostWatches)
		}
	}
	return out, nil
}

func (d *deps) setAlerts(ctx context.Context, in setAlertsIn) (alertsOut, error) {
	if _, err := editSetting(ctx, d.st, alertsSetting, func(p *alertPrefs) error { return d.change(ctx, p, in) }); err != nil {
		return alertsOut{}, err
	}
	return d.getAlerts(ctx, noIn{})
}

func (d *deps) change(ctx context.Context, p *alertPrefs, in setAlertsIn) (err error) {
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
	if in.Kinds != nil {
		p.Kinds = nil
		for _, k := range strings.Split(strings.ToLower(*in.Kinds), ",") {
			if k = strings.TrimSpace(k); k == "" || k == "all" {
				continue
			}
			if !slices.Contains(alertKinds, k) {
				return userErrorf("kinds must be of: %s, or all", strings.Join(alertKinds, ", "))
			}
			p.Kinds = append(p.Kinds, k)
		}
	}
	if in.Every != nil {
		if p.Every = *in.Every; p.Every < 15 || p.Every > 1440 {
			return userError("every_minutes must be from 15 to 1440")
		}
	}
	if in.Cooldown != nil {
		if p.Cooldown = *in.Cooldown; p.Cooldown < 1 || p.Cooldown > 168 {
			return userError("cooldown_hours must be from 1 to 168")
		}
	}
	if in.Quiet != nil {
		if p.QuietFrom, p.QuietTo = "", ""; strings.TrimSpace(*in.Quiet) != "" {
			m := quietHours.FindStringSubmatch(strings.TrimSpace(*in.Quiet))
			if m == nil {
				return userError("quiet_hours must be like 22:00-07:00, in EVE time")
			}
			p.QuietFrom, p.QuietTo = m[1]+":"+m[2], m[3]+":"+m[4]
		}
	}
	if in.WalletMin != nil {
		if p.WalletMin = *in.WalletMin; !(p.WalletMin >= 0) {
			return userError("wallet_below must not be negative")
		}
	}
	if in.Prices != nil {
		list, err := d.watches(ctx, *in.Prices)
		if err != nil {
			return err
		}
		words := make([]string, len(list)) // written anew, so that it reads the same later
		for i, w := range list {
			words[i] = fmt.Sprintf("%s %s %s", w.name, map[bool]string{true: "<", false: ">"}[w.below], strconv.FormatFloat(w.price, 'f', -1, 64))
		}
		p.Prices = strings.Join(words, "; ")
	}
	if in.Webhook != nil {
		if p.Webhook = ""; strings.TrimSpace(*in.Webhook) != "" {
			if p.Webhook, err = checkedWebhook(*in.Webhook); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p alertPrefs) wants(kind string) bool {
	return len(p.Kinds) == 0 || slices.Contains(p.Kinds, kind)
}

// quiet is whether a time is in the quiet hours, which may go past midnight.
func (p alertPrefs) quiet(now time.Time) bool {
	if p.QuietFrom == "" {
		return false
	}
	at := now.UTC().Format("15:04")
	if p.QuietFrom <= p.QuietTo {
		return at >= p.QuietFrom && at < p.QuietTo
	}
	return at >= p.QuietFrom || at < p.QuietTo
}

// findAlerts is all there is to tell now, from what is stored: the worker
// keeps that up to date, so nothing of a user's is asked of EVE for it.
func (d *deps) findAlerts(ctx context.Context, p alertPrefs) (out []alertOut, err error) {
	add := func(kind, key, format string, args ...any) {
		if p.wants(kind) {
			out = append(out, alertOut{At: rfc3339(d.now()), Kind: kind, Text: fmt.Sprintf(format, args...), key: kind + " " + key})
		}
	}
	still := *d
	still.esi = asStored{d.esi}
	b, err := still.dailyBrief(ctx, briefIn{whole: true})
	if err != nil {
		return nil, err
	}
	for _, q := range b.SkillQueues {
		add("skill_queue", q.Character+q.State, "%s: the skill queue is %s", q.Character, strings.ReplaceAll(strings.TrimSpace(strings.Replace(q.State, "ends_within_24h", "over at "+q.Ends, 1)), "_", " "))
	}
	jobs := map[string]int{}
	for _, j := range b.JobsReady {
		jobs[j.Character]++
	}
	for who, n := range jobs {
		add("industry_jobs", who, "%s: %d industry jobs are ready to deliver", who, n)
	}
	for _, c := range b.Colonies {
		if len(c.Attention) > 0 {
			add("planets", c.Character+c.Planet, "%s, %s: %s", c.Character, c.Planet, strings.Join(c.Attention, "; "))
		}
	}
	if n := len(b.Contracts); n > 0 {
		add("contracts", fmt.Sprint(n), "%d contracts need attention", n)
	}
	for _, o := range b.OrdersBeaten {
		add("market_orders", o.Character+o.Item+o.State, "%s: the order for %s is %s", o.Character, o.Item, o.State)
	}
	for _, k := range b.Kills {
		if k.Kind == "loss" {
			add("losses", fmt.Sprint(k.KillmailID), "%s lost a %s", k.Victim, k.Ship)
		}
	}
	if b.Wallet != nil && p.WalletMin > 0 && b.Wallet.Balance < p.WalletMin {
		add("wallet", "low", "the wallets have %.0f ISK, less than %.0f", b.Wallet.Balance, p.WalletMin)
	}
	if p.wants("home_danger") {
		g, err := d.goals(ctx)
		if err != nil {
			return nil, err
		}
		if y, ok, err := d.ref.SystemByName(ctx, g.Home); err != nil {
			return nil, err
		} else if ok && g.Home != "" {
			r := d.lookAt(ctx, []int64{y.ID}, func(string, ...any) {}).assess(y, travelling, d.now())
			if r.Level == riskHigh {
				add("home_danger", "high", "high danger in %s: %s", security.Sanitize(r.System), strings.Join(r.Why, "; "))
			}
		}
	}
	if p.wants("prices") && p.Prices != "" {
		list, err := d.watches(ctx, p.Prices)
		if err != nil {
			return nil, err
		}
		var ids []int32
		for _, w := range list {
			ids = append(ids, w.id)
		}
		books := d.booksAt(ctx, jitaHub(), ids, &answered{})
		for _, w := range list {
			q := books[w.id].Quote()
			switch {
			case w.below && q.Sell > 0 && q.Sell < w.price:
				add("prices", fmt.Sprintf("%d<%g", w.id, w.price), "%s sells for %s ISK in Jita, below %s", w.name, plain(q.Sell), plain(w.price))
			case !w.below && q.Buy > w.price:
				add("prices", fmt.Sprintf("%d>%g", w.id, w.price), "%s is bought for %s ISK in Jita, above %s", w.name, plain(q.Buy), plain(w.price))
			}
		}
	}
	slices.SortStableFunc(out, func(a, b alertOut) int { return strings.Compare(a.key, b.key) })
	return out, nil
}

// checkAlerts looks for one user, if it is time, and tells what is new.
func (d *deps) checkAlerts(ctx context.Context, send func(ctx context.Context, webhook, text string) error) error {
	p, err := setting[alertPrefs](ctx, d.st, alertsSetting)
	if err != nil || !p.Enabled {
		return err
	}
	s, err := setting[alertState](ctx, d.st, alertedSetting)
	if err != nil {
		return err
	}
	now := d.now()
	if now.Sub(s.Checked) < time.Duration(within(p.Every, alertEvery, 1440))*time.Minute || p.quiet(now) {
		return nil
	}
	found, err := d.findAlerts(ctx, p)
	if err != nil {
		return err
	}
	cooldown := time.Duration(within(p.Cooldown, alertCooldown, 168)) * time.Hour
	last, told := s.Told, map[string]time.Time{}
	for _, a := range found { // when it was told before decides who goes first
		if at, ok := last[a.key]; ok {
			told[a.key] = at
		}
	}
	for k, at := range last {
		if now.Sub(at) < cooldown {
			told[k] = at
		}
	}
	fresh := slices.DeleteFunc(found, func(a alertOut) bool { at, ok := last[a.key]; return ok && now.Sub(at) < cooldown })
	// What was never told goes first, then what was told the longest ago, so that
	// nothing waits forever behind the same others.
	slices.SortStableFunc(fresh, func(a, b alertOut) int { return last[a.key].Compare(last[b.key]) })
	before := s.Checked
	s.Checked, s.Told = now, told
	// What was sent is written down even when the time for this check is over.
	keep := func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return putSetting(ctx, d.st, alertedSetting, s)
	}
	tell := func(list []alertOut, sent bool) error {
		for i := range list {
			list[i].Sent, told[list[i].key] = sent, now
		}
		s.Recent = slices.Concat(list, s.Recent)
		s.Recent = s.Recent[:min(len(s.Recent), alertsKept)]
		return keep()
	}
	// Looking and sending take a while. What the user changed meanwhile counts
	// before anything is sent or counts as checked; the next check goes by it.
	changed := func() (bool, error) {
		is, err := setting[alertPrefs](ctx, d.st, alertsSetting)
		return !reflect.DeepEqual(is, p) || is.quiet(d.now()), err
	}
	if len(fresh) == 0 {
		if other, err := changed(); other || err != nil {
			return err
		}
		return keep()
	}
	s.Failed = ""
	for n := range alertMessages {
		if len(fresh) == 0 {
			break
		}
		if other, err := changed(); err != nil {
			return err
		} else if other {
			if n == 0 {
				return nil
			}
			s.Checked = before
			return keep()
		}
		if p.Webhook == "" {
			return tell(fresh[:min(len(fresh), alertsKept)], false) // the rest at the next check
		}
		text, most := message(fresh)
		if err := send(ctx, p.Webhook, text); err != nil {
			// Only what was delivered counts as told. The rest is tried again at
			// the next check.
			s.Failed = rfc3339(now) + ": " + err.Error()
			return keep()
		}
		if err := tell(fresh[:most], true); err != nil {
			return err
		}
		fresh = fresh[most:]
	}
	return nil
}

// message is as many of these alerts as fit into one, and how many they are.
func message(list []alertOut) (text string, n int) {
	text = "**EVE alerts**"
	for _, a := range list {
		line := "\n- " + a.Text
		if n > 0 && utf8.RuneCountInString(text+line) > messageRunes {
			break
		}
		text, n = text+line, n+1
	}
	return text, n
}

// Watcher checks for alerts of the users who turned them on.
type Watcher struct {
	users *accounts.Registry
	deps  func(*accounts.Space) *deps
	log   *slog.Logger
	http  *http.Client
}

// NewWatcher shares limits with the MCP handler.
func NewWatcher(ref RefData, e ESI, m Market, i Intel, sec Security) *Watcher {
	return &Watcher{users: sec.Users, log: sec.Log, deps: func(sp *accounts.Space) *deps {
		return &deps{st: sp.Store, ref: ref, esi: boundESI{e, sp, sec.Limits, sec.Now}, market: m, intel: i, now: sec.Now, log: sec.Log}
	}, http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Run checks until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	t := time.NewTicker(alertPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.check(ctx)
		}
	}
}

// check goes through the users one by one. What fails for one holds up nobody.
func (w *Watcher) check(ctx context.Context) {
	spaces, err := w.users.Active(ctx)
	if err != nil {
		w.log.Error("alerts: list users", "err", err)
		return
	}
	for _, sp := range spaces {
		uctx, cancel := sp.Bind(ctx)
		uctx, done := context.WithTimeout(uctx, alertBudget)
		if err := w.deps(sp).checkAlerts(uctx, w.send); err != nil && uctx.Err() == nil {
			w.log.Warn("alerts not checked", "user", sp.UserID(), "err", err)
		}
		done()
		cancel()
	}
}

// send posts to a user's own webhook. Its errors never have the address in
// them, which is a credential.
func (w *Watcher) send(ctx context.Context, webhook, text string) error {
	if r := []rune(text); len(r) > messageRunes {
		text = string(r[:messageRunes]) + "…"
	}
	body, err := json.Marshal(map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(body))
	if err != nil {
		return errors.New("the webhook is not a valid address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", config.UserAgent())
	res, err := w.http.Do(req)
	if err != nil {
		return errors.New("no answer from Discord")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("answer of Discord: HTTP %d", res.StatusCode)
	}
	return nil
}
