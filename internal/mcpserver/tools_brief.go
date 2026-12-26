package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	briefRows = 10
	briefDay  = 24 * time.Hour
	// briefBudget is for everything together: the parts then use what there is.
	briefBudget = 25 * time.Second
)

type briefIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Short      bool   `json:"short,omitempty" jsonschema:"only the priorities, wallet and net worth, such as to be read aloud; the lists then stay empty"`

	whole bool // for alerts: lists are not cut, and only losses are looked at
}

type briefSlots struct {
	Character string `json:"character"`
	Free      string `json:"free_slots"`
}

type briefHome struct {
	System string   `json:"system"`
	Risk   string   `json:"risk" jsonschema:"lower, elevated, high, or unknown, which is not safe"`
	Why    []string `json:"why"`
}

type briefQueue struct {
	Character string `json:"character"`
	State     string `json:"state" jsonschema:"empty, paused, or ends_within_24h"`
	Ends      string `json:"ends,omitempty"`
}

type briefOut struct {
	Since         string            `json:"since" jsonschema:"what happened is from here on"`
	Priorities    []string          `json:"priorities" jsonschema:"what needs doing, the most urgent first, in short sentences"`
	IdleSlots     []briefSlots      `json:"idle_job_slots,omitempty" jsonschema:"of characters who have jobs or skills for more than one"`
	Home          *briefHome        `json:"home_system,omitempty" jsonschema:"danger where the user said they live; absent when no home system is stored"`
	Goals         *goals            `json:"goals,omitempty" jsonschema:"what the user stored; plan_finances tells how far they are"`
	SkillQueues   []briefQueue      `json:"skill_queues" jsonschema:"only those that need something"`
	JobsReady     []jobOut          `json:"jobs_ready_to_deliver"`
	JobsEnding    []jobOut          `json:"jobs_ending_within_24h"`
	Colonies      []briefColony     `json:"colonies_needing_attention"`
	Contracts     []contractOut     `json:"contracts_needing_attention" jsonschema:"offered to my characters, in progress, expired, or expiring within 24h"`
	OrdersEnded   []endedOut        `json:"market_orders_ended"`
	OrdersBeaten  []orderOut        `json:"market_orders_beaten" jsonschema:"in Jita, and no longer the best price"`
	Wallet        *briefWallet      `json:"wallet,omitempty"`
	NetWorth      *briefWorth       `json:"net_worth,omitempty"`
	Kills         []killOut         `json:"kills_and_losses"`
	Notifications []notificationOut `json:"notifications" jsonschema:"the important ones"`
	UnreadMail    []mailOut         `json:"unread_mail"`
	Events        []briefEvent      `json:"events_within_48h"`
	Waiting       int               `json:"actions_waiting" jsonschema:"for my approval on the panel"`
	More          map[string]int    `json:"more,omitempty" jsonschema:"how many more there are per list"`
	Notes         []string          `json:"notes,omitempty"`
	DataAsOf      string            `json:"data_as_of" jsonschema:"age of the oldest data used"`

	whole bool
}

type briefColony struct {
	Character  string   `json:"character"`
	Planet     string   `json:"planet"`
	Attention  []string `json:"attention,omitempty"`
	NextExpiry string   `json:"next_expiry,omitempty"`
}

type briefWallet struct {
	Balance  float64 `json:"balance"`
	Income   float64 `json:"income"`
	Spending float64 `json:"spending"`
}

type briefWorth struct {
	Total  float64  `json:"total"`
	Change *float64 `json:"change,omitempty" jsonschema:"since yesterday, when known"`
}

type briefEvent struct {
	At         string `json:"at"`
	Title      string `json:"title"`
	WrittenBy  string `json:"written_by"`
	MyResponse any    `json:"my_response"`
}

func (d *deps) briefTools() []tool {
	return []tool{newTool("daily_brief", "What happened to my characters in the last 24 hours and what needs me now: skill queues, industry jobs, planets, contracts, market orders, wallet, net worth, kills and losses, and where it is turned on mail, notifications and events. "+
		"Begins with the priorities; short gives only those. Use it for questions like \"what's up\" or \"what should I do today\"; find_opportunities tells what earns the most, and the other tools have the details.",
		Public, guarded(d, "daily_brief", d.dailyBrief))}
}

// asStored is EVE without bringing anything up to date.
type asStored struct{ userESI }

func (asStored) EnsureFresh(context.Context, int64, string) error { return nil }

// firstOf cuts a list and counts what it cut.
func firstOf[T any](out *briefOut, name string, list []T, omitted int) []T {
	if n := len(list) - briefRows; n > 0 && !out.whole {
		list, omitted = list[:briefRows], omitted+n
	}
	if omitted > 0 {
		out.More[name] = omitted
	}
	if list == nil {
		list = []T{}
	}
	return list
}

func (d *deps) dailyBrief(ctx context.Context, in briefIn) (briefOut, error) {
	now := d.now()
	soon := func(at string, in time.Duration) bool {
		t, err := time.Parse(time.RFC3339, at)
		return err == nil && t.Before(now.Add(in))
	}
	out := briefOut{Since: rfc3339(now.Add(-briefDay)), SkillQueues: []briefQueue{}, More: map[string]int{}, whole: in.whole}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	rctx, cancel := context.WithTimeout(ctx, briefBudget)
	d.refreshAll(rctx, chars, "skillqueue", "industry_jobs", "planets", "contracts", "orders", "order_history",
		"wallet", "wallet_journal", "assets", "kills")
	social := slices.DeleteFunc(slices.Clone(chars), func(c store.Character) bool { return !perms.On(c, perms.Social) })
	d.refreshAll(rctx, social, "mail", "notifications", "calendar")
	cancel()
	still := *d
	still.esi = asStored{d.esi}

	var quiet []string // an option that is off needs no mention every day
	for _, c := range chars {
		quiet = append(quiet, optionOff(c, perms.Social).Error())
	}
	// part takes one tool's answer. What only it can't tell is a note; the
	// brief goes on.
	part := func(asOf string, notes []string, err error) (ok bool, fatal error) {
		var ue userError
		if errors.As(err, &ue) {
			notes, fatal = append(notes, ue.Error()), nil
		} else {
			fatal = err
		}
		for _, n := range notes {
			if !slices.Contains(out.Notes, n) && !slices.Contains(quiet, n) {
				out.Notes = append(out.Notes, n)
			}
		}
		// RFC 3339 in UTC sorts by time. What was never fetched has a note.
		if err == nil && asOf != "" && asOf != never && (out.DataAsOf == "" || asOf < out.DataAsOf) {
			out.DataAsOf = asOf
		}
		return err == nil, fatal
	}

	for _, c := range chars {
		q, err := still.getSkillQueue(ctx, queueIn{Character: c.Name})
		if ok, err := part(q.DataAsOf, nil, err); err != nil {
			return out, err
		} else if !ok {
			continue
		}
		for _, f := range q.Flags {
			b := briefQueue{Character: q.Character, State: f, Ends: q.QueueEnds}
			if f == "queue_empty" {
				b.State, b.Ends = "empty", ""
			}
			out.SkillQueues = append(out.SkillQueues, b)
		}
	}

	jobs, err := still.getIndustryJobs(ctx, jobsIn{Characters: in.Characters, Limit: 60})
	if _, err := part(jobs.DataAsOf, jobs.Notes, err); err != nil {
		return out, err
	}
	out.JobsReady = firstOf(&out, "jobs_ready_to_deliver", jobs.Ready, jobs.ReadyOmitted)
	for _, s := range jobs.Slots {
		var free []string
		for _, k := range []struct {
			name string
			slotsOut
		}{{"manufacturing", s.Manufacturing}, {"science", s.Science}, {"reactions", s.Reactions}} {
			// Everybody has one slot; more of them took training.
			if k.Total > 1 && k.Used < k.Total {
				free = append(free, fmt.Sprintf("%d of %d %s", k.Total-k.Used, k.Total, k.name))
			}
		}
		if len(free) > 0 {
			out.IdleSlots = append(out.IdleSlots, briefSlots{s.Character, strings.Join(free, ", ")})
		}
	}
	ending := slices.DeleteFunc(slices.Clone(jobs.Running), func(j jobOut) bool { return !soon(j.Ends, briefDay) })
	if len(ending) < len(jobs.Running) {
		jobs.RunningOmitted = 0 // they end later still
	}
	out.JobsEnding = firstOf(&out, "jobs_ending_within_24h", ending, jobs.RunningOmitted)

	planets, err := still.getPlanets(ctx, planetsIn{Characters: in.Characters, Limit: 50})
	if _, err := part(planets.DataAsOf, planets.Notes, err); err != nil {
		return out, err
	}
	var colonies []briefColony
	for _, c := range planets.Colonies {
		if len(c.Attention) > 0 || soon(c.NextExpiry, briefDay) {
			colonies = append(colonies, briefColony{c.Character, c.Planet, c.Attention, c.NextExpiry})
		}
	}
	if planets.Omitted > 0 {
		out.More["colonies_not_looked_at"] = planets.Omitted
	}
	out.Colonies = firstOf(&out, "colonies_needing_attention", colonies, 0)

	contracts, err := still.getContracts(ctx, contractsIn{Characters: in.Characters, Limit: briefRows, attention: true})
	if _, err := part(contracts.DataAsOf, contracts.Notes, err); err != nil {
		return out, err
	}
	mine := map[string]bool{}
	for _, c := range chars {
		mine[security.Sanitize(c.Name)] = true
	}
	for i := range contracts.Contracts { // get_contracts has the items
		c := &contracts.Contracts[i]
		c.Items, c.Wanted, c.ItemsOmitted = nil, nil, 0
	}
	out.Contracts = firstOf(&out, "contracts_needing_attention", contracts.Contracts, contracts.Omitted)

	market, err := still.getMarketActivity(ctx, activityIn{Characters: in.Characters, Days: 1, Limit: 100})
	if _, err := part(market.DataAsOf, market.Notes, err); err != nil {
		return out, err
	}
	if market.OrdersOmitted > 0 {
		out.More["market_orders_not_compared"] = market.OrdersOmitted
	}
	out.OrdersEnded = firstOf(&out, "market_orders_ended", market.Ended, market.EndedOmitted)
	out.OrdersBeaten = firstOf(&out, "market_orders_beaten",
		slices.DeleteFunc(market.Orders, func(o orderOut) bool { return o.State != "undercut" && o.State != "outbid" }), 0)

	wallet, err := still.getWallet(ctx, walletIn{Characters: in.Characters, Days: 1, Limit: 1})
	if ok, err := part(wallet.DataAsOf, wallet.Notes, err); err != nil {
		return out, err
	} else if ok {
		out.Wallet = &briefWallet{wallet.Balance, wallet.Income, wallet.Spending}
	}
	worth, err := still.getNetWorth(ctx, worthIn{Characters: in.Characters})
	if ok, err := part(worth.DataAsOf, worth.Notes, err); err != nil {
		return out, err
	} else if ok && len(worth.Characters) > 0 {
		out.NetWorth = &briefWorth{Total: worth.Total}
		if v, ok := worth.Change["1d"]; ok {
			out.NetWorth.Change = &v
		}
	}

	ask := killsIn{Characters: in.Characters, Days: 1, Limit: briefRows}
	if in.whole {
		ask.Only, ask.Limit = "losses", 100
	}
	kills, err := still.getKills(ctx, ask)
	if _, err := part(kills.DataAsOf, kills.Notes, err); err != nil {
		return out, err
	}
	out.Kills = firstOf(&out, "kills_and_losses", kills.List, kills.Omitted)

	if len(social) > 0 {
		if err := still.briefSocial(ctx, in, soon, part, &out); err != nil {
			return out, err
		}
	}
	out.Notifications = firstOf(&out, "notifications", out.Notifications, 0)
	out.UnreadMail = firstOf(&out, "unread_mail", out.UnreadMail, 0)
	out.Events = firstOf(&out, "events_within_48h", out.Events, 0)

	actions, err := still.checkActions(ctx, noIn{})
	if err != nil {
		return out, err
	}
	for _, a := range actions.Actions {
		if a.State == string(store.ActionWaiting) && mine[a.Character] {
			out.Waiting++
		}
	}
	g, err := d.goals(ctx)
	if err != nil {
		return out, err
	}
	if g != (goals{}) {
		out.Goals = &g
	}
	if g.Home != "" {
		y, ok, err := d.ref.SystemByName(ctx, g.Home)
		if err != nil {
			return out, err
		}
		if ok {
			r := d.lookAt(ctx, []int64{y.ID}, func(string, ...any) {}).assess(y, travelling, now)
			out.Home = &briefHome{security.Sanitize(r.System), r.Level, r.Why}
		}
	}
	out.Priorities = out.priorities()
	if in.Short {
		out = briefOut{Since: out.Since, Priorities: out.Priorities, Wallet: out.Wallet, NetWorth: out.NetWorth, Home: out.Home, Notes: out.Notes, DataAsOf: out.DataAsOf, Waiting: out.Waiting, SkillQueues: []briefQueue{},
			JobsReady: []jobOut{}, JobsEnding: []jobOut{}, Colonies: []briefColony{}, Contracts: []contractOut{}, OrdersEnded: []endedOut{}, OrdersBeaten: []orderOut{}, Kills: []killOut{},
			Notifications: []notificationOut{}, UnreadMail: []mailOut{}, Events: []briefEvent{}}
	}
	return out, nil
}

// priorities puts what needs doing into short sentences.
func (b *briefOut) priorities() []string {
	out := []string{}
	say := func(n int, format string, args ...any) {
		if n > 0 {
			out = append(out, fmt.Sprintf(format, args...))
		}
	}
	names := func(state string) (l []string) {
		for _, q := range b.SkillQueues {
			if q.State == state {
				l = append(l, q.Character)
			}
		}
		return l
	}
	for _, q := range []struct{ state, says string }{{"empty", "Fill the empty skill queue of %s."}, {"paused", "The skill queue of %s is paused."}} {
		if l := names(q.state); len(l) > 0 {
			say(1, q.says, strings.Join(l, ", "))
		}
	}
	if b.Home != nil && b.Home.Risk == riskHigh {
		say(1, "It is dangerous in %s now: %s.", b.Home.System, strings.Join(b.Home.Why, "; "))
	}
	count := func(name string, shown int) int { return shown + b.More[name] }
	say(b.Waiting, "%d actions wait for your approval on the panel.", b.Waiting)
	n := count("jobs_ready_to_deliver", len(b.JobsReady))
	say(n, "Deliver %d finished industry jobs.", n)
	n = count("colonies_needing_attention", len(b.Colonies))
	say(n, "Look after %d planetary colonies.", n)
	n = count("contracts_needing_attention", len(b.Contracts))
	say(n, "%d contracts need attention.", n)
	for _, s := range b.IdleSlots {
		say(1, "%s has free job slots: %s.", s.Character, s.Free)
	}
	n = count("market_orders_beaten", len(b.OrdersBeaten))
	say(n, "%d market orders are no longer the best price.", n)
	if l := names("ends_within_24h"); len(l) > 0 {
		say(1, "The skill queue of %s ends within a day.", strings.Join(l, ", "))
	}
	n = count("jobs_ending_within_24h", len(b.JobsEnding))
	say(n, "%d industry jobs end within a day.", n)
	return out
}

func (d *deps) briefSocial(ctx context.Context, in briefIn, soon func(string, time.Duration) bool, part func(string, []string, error) (bool, error), out *briefOut) error {
	notices, err := d.getNotifications(ctx, notificationsIn{Characters: in.Characters, Days: 1})
	if _, err := part(notices.DataAsOf, notices.Notes, err); err != nil {
		return err
	}
	out.Notifications = slices.DeleteFunc(notices.Notifications, func(n notificationOut) bool { return !n.Important })
	mails, err := d.searchMail(ctx, searchMailIn{Characters: in.Characters, UnreadOnly: true, Days: 7})
	if _, err := part("", mails.Notes, err); err != nil {
		return err
	}
	out.UnreadMail = mails.Mails
	events, err := d.getCalendar(ctx, calendarIn{Characters: in.Characters, Days: 2})
	if _, err := part(events.DataAsOf, events.Notes, err); err != nil {
		return err
	}
	for _, e := range events.Events {
		if soon(e.Starts, 2*briefDay) {
			out.Events = append(out.Events, briefEvent{e.Starts, e.Title, e.WrittenBy, e.Responses})
		}
	}
	return nil
}
