package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

func (d *deps) financeTools() []tool {
	return []tool{
		newTool("get_finances", "Compare my income and spending by day, week or month, by what they came from, by character and by account, beside ships lost, PLEX bought, ore mined and net worth. "+
			"What my own characters sent each other is left out. Use it for questions about trends, about which account earns what, and about income over time; get_wallet lists single entries.",
			Public, guarded(d, "get_finances", d.getFinances)),
		newTool("plan_finances", "Work out whether my income pays for Omega time bought with PLEX, how long a PLEX savings goal takes, what I must earn a day, week and month, how many hours that is, and whether more accounts pay for themselves. "+
			"Uses the current PLEX price, what I really earned, and my stored goals; every goal can be given here instead to try something out. Ask the user what they want to pay with ISK if no goal is stored.",
			Public, guarded(d, "plan_finances", d.planFinances)),
		newTool("get_goals", "Get the goals and preferences I have stored: accounts to pay with ISK, PLEX to save, reserve, income goal, playing time, home system and how much risk I accept.",
			Public, guarded(d, "get_goals", d.getGoals)),
		newSettingTool("set_goals", "Store my goals and preferences on this server; what is not given stays as it is. It changes nothing in the game.",
			guarded(d, "set_goals", d.setGoals)),
	}
}

// Where ISK comes from and goes to, by EVE's types of journal entries.
var flowKinds = []struct {
	kind  string
	types []string // the beginnings of ref_type
}{
	{"market", []string{"market_", "transaction_tax", "brokers_fee"}},
	{"bounties and missions", []string{"bounty_", "agent_", "ess_", "corporate_reward", "daily_goal", "project_", "mission_", "encounter_"}},
	{"industry", []string{"manufacturing", "industry_job", "researching_", "copying", "reaction", "reprocessing_", "reverse_engineering"}},
	{"planets", []string{"planetary_"}},
	{"contracts", []string{"contract_"}},
	{"insurance", []string{"insurance"}},
	{"transfers", []string{"player_donation", "corporation_", "player_trading"}},
}

func flowKind(refType string) string {
	for _, k := range flowKinds {
		if slices.ContainsFunc(k.types, func(t string) bool { return strings.HasPrefix(refType, t) }) {
			return k.kind
		}
	}
	return "other"
}

type financesIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Period     string `json:"period,omitempty" jsonschema:"month (the default), week (from Monday) or day"`
	Periods    int    `json:"periods,omitempty" jsonschema:"how many, the current one included: default 6 months, 8 weeks or 14 days, at most 60"`
}

type flowOut struct {
	Kind     string  `json:"kind"`
	Income   float64 `json:"income"`
	Spending float64 `json:"spending"`
	Net      float64 `json:"net"`
}

type financePeriod struct {
	From       string    `json:"from"`
	Income     float64   `json:"income"`
	Spending   float64   `json:"spending"`
	Net        float64   `json:"net" jsonschema:"change of the wallets by income and spending"`
	ByKind     []flowOut `json:"by_kind"`
	PLEX       int64     `json:"plex_bought,omitempty"`
	PLEXCost   float64   `json:"plex_cost,omitempty" jsonschema:"is part of spending"`
	ShipLosses float64   `json:"ship_losses" jsonschema:"value of my ships and pods that were destroyed, with cargo; not part of spending"`
	ShipsLost  int       `json:"ships_lost"`
	Mined      float64   `json:"mined_value" jsonschema:"what was mined, at today's average prices; not income until it is sold"`
	NetWorth   *float64  `json:"net_worth_at_end,omitempty" jsonschema:"recorded once a day since the characters were added; absent when it is not known for all"`
	Partial    bool      `json:"partial,omitempty" jsonschema:"the period is not over yet, or somebody's history begins in it or after it"`
}

type financeShare struct {
	Name     string  `json:"name"`
	Income   float64 `json:"income"`
	Spending float64 `json:"spending"`
	Net      float64 `json:"net"`
}

type financesOut struct {
	Periods     []financePeriod `json:"periods" jsonschema:"the newest first"`
	Income      float64         `json:"income" jsonschema:"of all periods"`
	Spending    float64         `json:"spending"`
	Net         float64         `json:"net"`
	Transfers   float64         `json:"between_my_characters" jsonschema:"sent from one of my characters to another; in no other number"`
	ByCharacter []financeShare  `json:"by_character"`
	ByAccount   []financeShare  `json:"by_account,omitempty" jsonschema:"by account label; absent when no labels are set"`
	Assumptions []string        `json:"assumptions"`
	answered
}

// periodStart is the beginning of the day, week or month of a time, in EVE time.
func periodStart(t time.Time, period string) time.Time {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "week":
		return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	case "month":
		return monthOf(t)
	}
	return day
}

func periodAfter(t time.Time, period string, n int) time.Time {
	switch period {
	case "week":
		return t.AddDate(0, 0, 7*n)
	case "month":
		return t.AddDate(0, n, 0)
	}
	return t.AddDate(0, 0, n)
}

// flow is one journal entry as the finances see it.
type flow struct {
	esidata.JournalEntry
	own bool // from one of the user's characters to another
}

// split is what an entry adds to income and to spending. ISK that was only set
// aside and comes back, as from a cancelled buy order, is no income.
func (f flow) split() (income, spending float64) {
	if f.RefType == "market_escrow" || strings.HasSuffix(f.RefType, "_refund") {
		return 0, -f.Amount
	}
	return max(f.Amount, 0), max(-f.Amount, 0)
}

// flows is a character's journal. begins is its oldest entry of all.
func (d *deps) flows(ctx context.Context, c store.Character, mine map[int64]bool, since time.Time) (out []flow, begins time.Time, err error) {
	list, err := recordsAs[esidata.JournalEntry](ctx, d, c.ID, "wallet_journal", time.Time{})
	if err != nil {
		return nil, begins, err
	}
	for _, j := range list {
		if begins.IsZero() || j.Date.Before(begins) {
			begins = j.Date
		}
		if j.Date.Before(since) {
			continue
		}
		other := j.SecondPartyID
		if other == c.ID {
			other = j.FirstPartyID
		}
		// A tax or fee of a deal between two of them is really spent.
		direct := j.RefType == "player_donation" || j.RefType == "player_trading" || strings.HasPrefix(j.RefType, "contract_price")
		out = append(out, flow{j, direct && other != c.ID && mine[other]})
	}
	return out, begins, nil
}

func (d *deps) ownIDs(ctx context.Context) (map[int64]bool, error) {
	all, err := d.st.ListCharacters(ctx)
	mine := map[int64]bool{}
	for _, c := range all {
		mine[c.ID] = true
	}
	return mine, err
}

func (d *deps) getFinances(ctx context.Context, in financesIn) (financesOut, error) {
	out := financesOut{Periods: []financePeriod{}, ByCharacter: []financeShare{}, Assumptions: []string{
		"income and spending are what the wallets show: goods not sold yet are no income, and what was spent on them is spending already",
		"what characters of the user sent each other directly is left out; goods sold to oneself on the market can't be told and count twice",
		"ISK of a corporation counts only when it reaches or leaves a character's wallet"}}
	period := cmp.Or(strings.ToLower(strings.TrimSpace(in.Period)), "month")
	usual := map[string]int{"month": 6, "week": 8, "day": 14}[period]
	if usual == 0 {
		return out, userError("period must be month, week or day")
	}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "wallet_journal")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	d.freshen(ctx, chars, "wallet_transactions", "kills", "mining")
	mine, err := d.ownIDs(ctx)
	if err != nil {
		return out, err
	}
	n := within(in.Periods, usual, 60)
	current := periodStart(d.now(), period)
	first := periodAfter(current, period, 1-n)
	type sums struct {
		financePeriod
		kinds map[string]*flowOut
		worth float64
		known int
	}
	all := map[time.Time]*sums{}
	for i := range n {
		at := periodAfter(first, period, i)
		all[at] = &sums{financePeriod: financePeriod{From: at.Format(time.DateOnly), Partial: at.Equal(current)}, kinds: map[string]*flowOut{}}
	}
	at := func(t time.Time) *sums { return all[periodStart(t, period)] } // nil when it is not shown
	prices := d.averages(ctx)
	accounts := map[string]*financeShare{}
	labels := false
	for _, c := range chars {
		who := financeShare{Name: security.Sanitize(c.Name)}
		list, begins, err := d.flows(ctx, c, mine, first)
		if err != nil {
			return out, err
		}
		for start, s := range all {
			if begins.IsZero() || start.Before(begins.UTC().Truncate(24*time.Hour)) {
				s.Partial = true
			}
		}
		for _, f := range list {
			s := at(f.Date)
			if s == nil {
				continue
			}
			income, spending := f.split()
			if f.own {
				out.Transfers += spending
				continue
			}
			k := flowKind(f.RefType)
			if s.kinds[k] == nil {
				s.kinds[k] = &flowOut{Kind: k}
			}
			s.kinds[k].Income += income
			s.kinds[k].Spending += spending
			s.Income += income
			s.Spending += spending
			who.Income += income
			who.Spending += spending
		}
		txs, err := recordsAs[esidata.Transaction](ctx, d, c.ID, "wallet_transaction", first)
		if err != nil {
			return out, err
		}
		for _, t := range txs {
			if s := at(t.Date); s != nil && t.IsBuy && t.IsPersonal && t.TypeID == market.PLEX {
				s.PLEX += t.Quantity
				s.PLEXCost += t.UnitPrice * float64(t.Quantity)
			}
		}
		lost, err := recordsAs[esidata.Killmail](ctx, d, c.ID, killRecords, first)
		if err != nil {
			return out, err
		}
		for _, k := range lost {
			if s := at(k.Time); s != nil && k.Victim.CharacterID == c.ID {
				s.ShipsLost++
				s.ShipLosses += killValue(k, prices)
			}
		}
		dug, err := recordsAs[esidata.Mined](ctx, d, c.ID, "mining", first)
		if err != nil {
			return out, err
		}
		for _, m := range dug {
			if day, err := time.Parse(time.DateOnly, m.Date); err == nil && at(day) != nil {
				at(day).Mined += float64(m.Quantity) * prices[m.TypeID]
			}
		}
		worth, err := d.worthHistory(ctx, c.ID, int(d.now().Sub(first).Hours()/24)+1)
		if err != nil {
			return out, err
		}
		for start, s := range all {
			end := periodAfter(start, period, 1).Add(-time.Second)
			if end.After(d.now()) {
				end = d.now()
			}
			if v, ok := worthOn(worth, syncer.Day(end)); ok {
				s.worth += v
				s.known++
			}
		}
		label := security.Sanitize(c.AccountLabel)
		labels = labels || label != ""
		label = cmp.Or(label, "without a label")
		if accounts[label] == nil {
			accounts[label] = &financeShare{Name: label}
		}
		accounts[label].Income += who.Income
		accounts[label].Spending += who.Spending
		out.Income += who.Income
		out.Spending += who.Spending
		who.round()
		out.ByCharacter = append(out.ByCharacter, who)
	}
	if len(prices) == 0 {
		out.note(noPrices)
	}
	byNet := func(a, b financeShare) int { return cmp.Or(cmp.Compare(b.Net, a.Net), cmp.Compare(a.Name, b.Name)) }
	slices.SortFunc(out.ByCharacter, byNet)
	if labels {
		for _, a := range accounts {
			a.round()
			out.ByAccount = append(out.ByAccount, *a)
		}
		slices.SortFunc(out.ByAccount, byNet)
	}
	for i := n - 1; i >= 0; i-- {
		s := all[periodAfter(first, period, i)]
		p := s.financePeriod
		p.ByKind = []flowOut{}
		for _, k := range s.kinds {
			p.ByKind = append(p.ByKind, flowOut{k.Kind, isk(k.Income), isk(k.Spending), isk(k.Income - k.Spending)})
		}
		slices.SortFunc(p.ByKind, func(a, b flowOut) int {
			return cmp.Or(cmp.Compare(b.Income+b.Spending, a.Income+a.Spending), cmp.Compare(a.Kind, b.Kind))
		})
		if s.known == len(chars) && len(chars) > 0 {
			w := isk(s.worth)
			p.NetWorth = &w
		}
		p.Net = isk(p.Income - p.Spending)
		p.Income, p.Spending, p.PLEXCost, p.ShipLosses, p.Mined = isk(p.Income), isk(p.Spending), isk(p.PLEXCost), isk(p.ShipLosses), isk(p.Mined)
		out.Periods = append(out.Periods, p)
	}
	out.Net = isk(out.Income - out.Spending)
	out.Income, out.Spending, out.Transfers = isk(out.Income), isk(out.Spending), isk(out.Transfers)
	return out, nil
}

func (s *financeShare) round() {
	s.Net = isk(s.Income - s.Spending)
	s.Income, s.Spending = isk(s.Income), isk(s.Spending)
}

const (
	usualOmegaDays = 30
	usualOmegaPLEX = 500
	leastBasis     = 7 // days of history that say something about income
)

type planFinancesIn struct {
	Characters    string   `json:"characters,omitempty" jsonschema:"whose income and wallets count: a character name, an account label, or all (the default)"`
	OmegaAccounts *int     `json:"omega_accounts,omitempty" jsonschema:"accounts whose Omega is paid with ISK; default: the stored goal"`
	OmegaDays     int      `json:"omega_days,omitempty" jsonschema:"days of Omega bought at once; default: the stored goal, or 30"`
	OmegaPLEX     int      `json:"omega_plex,omitempty" jsonschema:"what that costs for one account in PLEX; default: the stored goal, or 500 for 30 days. Give it for other lengths and for discounts"`
	PLEXSavings   *int     `json:"plex_savings_goal,omitempty" jsonschema:"PLEX to save up; default: the stored goal"`
	Reserve       *float64 `json:"reserve_isk,omitempty" jsonschema:"ISK not to be spent; default: the stored goal"`
	MonthlyIncome *float64 `json:"expected_monthly_income_isk,omitempty" jsonschema:"net income of 30 days to plan with, instead of what was really earned"`
	PLEXPrice     float64  `json:"plex_price,omitempty" jsonschema:"ISK for one PLEX, instead of the current price"`
	PerHour       float64  `json:"isk_per_hour,omitempty" jsonschema:"what an hour of playing earns; default: worked out from the income and hours_per_week"`
	HoursPerWeek  float64  `json:"hours_per_week,omitempty" jsonschema:"default: the stored goal"`
	More          int      `json:"additional_accounts,omitempty" jsonschema:"also work out what so many more accounts would have to earn"`
	Basis         int      `json:"basis_days,omitempty" jsonschema:"how many days of history the income is taken from, default 30, at most 365"`
}

type plexOut struct {
	Price     float64 `json:"isk_per_plex" jsonschema:"on average, to buy at once the bigger of a month's Omega and what the savings goal lacks; the more PLEX, the higher, so each cost here is at the price of its own amount"`
	BuyOrders float64 `json:"highest_buy_order,omitempty" jsonschema:"about what it costs with patience"`
	Source    string  `json:"source"`
	AsOf      string  `json:"prices_from,omitempty"`
}

type incomeOut struct {
	Days     float64 `json:"days_of_history" jsonschema:"what it is based on; can be fewer than asked for"`
	Income   float64 `json:"income_per_30_days"`
	Spending float64 `json:"spending_per_30_days" jsonschema:"without PLEX"`
	PLEX     float64 `json:"spent_on_plex_per_30_days"`
	Net      float64 `json:"net_per_30_days" jsonschema:"income minus spending, before PLEX"`
	PerHour  float64 `json:"net_per_hour_played,omitempty"`
	Source   string  `json:"source"`
}

type omegaOut struct {
	Accounts int      `json:"accounts"`
	PLEX     int      `json:"plex_for_one_account"`
	Days     int      `json:"for_days"`
	PerMonth float64  `json:"isk_per_30_days" jsonschema:"for all these accounts"`
	Status   string   `json:"status" jsonschema:"covered: income pays for it; short: it does not; unknown"`
	Left     *float64 `json:"left_per_30_days,omitempty" jsonschema:"income after Omega; negative is what is missing"`
	Runway   *float64 `json:"days_until_wallet_is_at_reserve,omitempty" jsonschema:"when it is short"`
	needISK
}

// needISK is what has to be earned.
type needISK struct {
	Day   float64  `json:"needed_per_day"`
	Week  float64  `json:"needed_per_week"`
	Month float64  `json:"needed_per_30_days"`
	Hours *float64 `json:"hours_per_week_needed,omitempty" jsonschema:"at what an hour earns; absent when that is not known"`
}

type savingsOut struct {
	Goal    int      `json:"plex_goal"`
	Owned   int64    `json:"plex_owned" jsonschema:"among the assets, and in the vault as the user told"`
	Missing int64    `json:"plex_missing"`
	Cost    float64  `json:"cost_of_missing"`
	FromNow float64  `json:"payable_now" jsonschema:"from the wallets, above the reserve"`
	Days    *float64 `json:"days_to_goal,omitempty" jsonschema:"at the income left after Omega; absent when it is never reached"`
	Date    string   `json:"date,omitempty"`
}

type expandOut struct {
	Accounts int      `json:"additional_accounts"`
	PerMonth float64  `json:"isk_per_30_days" jsonschema:"their Omega"`
	EachMust float64  `json:"each_must_earn_per_30_days" jsonschema:"to pay for itself"`
	Average  *float64 `json:"current_accounts_earn_on_average,omitempty" jsonschema:"net in 30 days, by account label"`
	Pays     string   `json:"assessment"`
}

type forecastOut struct {
	Days   int     `json:"in_days"`
	Wallet float64 `json:"wallets" jsonschema:"at the same income and spending, with Omega paid; no PLEX saved"`
}

type planFinancesOut struct {
	PLEX        plexOut       `json:"plex"`
	Wallet      float64       `json:"wallets"`
	Reserve     float64       `json:"reserve"`
	Income      *incomeOut    `json:"income,omitempty" jsonschema:"absent when there is no history to tell it from"`
	Omega       *omegaOut     `json:"omega,omitempty" jsonschema:"absent when no account is to be paid with ISK"`
	Savings     *savingsOut   `json:"plex_savings,omitempty"`
	Goal        *needISK      `json:"income_goal,omitempty" jsonschema:"what the stored income goal takes"`
	GoalReached *bool         `json:"income_goal_reached,omitempty"`
	Expansion   *expandOut    `json:"expansion,omitempty"`
	Forecast    []forecastOut `json:"forecast,omitempty"`
	Assumptions []string      `json:"assumptions"`
	answered
}

func (d *deps) planFinances(ctx context.Context, in planFinancesIn) (planFinancesOut, error) {
	out := planFinancesOut{Assumptions: []string{}}
	g, err := d.goals(ctx)
	if err != nil {
		return out, err
	}
	accounts, savings, reserve := g.OmegaAccounts, g.PLEXSavings, g.Reserve
	if in.OmegaAccounts != nil {
		accounts = *in.OmegaAccounts
	}
	if in.PLEXSavings != nil {
		savings = *in.PLEXSavings
	}
	if in.Reserve != nil {
		reserve = *in.Reserve
	}
	days, plex := cmp.Or(in.OmegaDays, g.OmegaDays, usualOmegaDays), in.OmegaPLEX
	if plex == 0 && days == cmp.Or(g.OmegaDays, usualOmegaDays) { // the stored price is of the stored time
		plex = g.OmegaPLEX
	}
	switch {
	case accounts < 0 || accounts > 1000 || in.More < 0 || in.More > 1000:
		return out, userError("the number of accounts must be from 0 to 1000")
	case days < 1 || days > 3650 || plex < 0 || savings < 0 || !(reserve >= 0) || !(in.PLEXPrice >= 0) || !(in.PerHour >= 0):
		return out, userError("amounts must not be negative, and omega_days must be from 1 to 3650")
	case plex > mostOmegaPLEX || savings > mostPLEX:
		return out, userErrorf("omega_plex must be at most %d and plex_savings_goal at most %d", mostOmegaPLEX, mostPLEX)
	case !(in.HoursPerWeek >= 0 && in.HoursPerWeek <= 168):
		return out, userError("hours_per_week must be from 0 to 168")
	case plex == 0 && days != usualOmegaDays && accounts+in.More > 0:
		return out, userErrorf("give omega_plex: what %d days of Omega cost in PLEX, as the in-game store shows it. Only the usual price of 30 days is known here", days)
	}
	if plex == 0 {
		plex = usualOmegaPLEX
		if accounts+in.More > 0 {
			out.Assumptions = append(out.Assumptions, fmt.Sprintf("Omega costs %d PLEX for %d days, the usual price; EVE's API does not tell it, so check the in-game store and give omega_plex if it differs", plex, days))
		}
	}

	chars, asOf, notes, err := d.gather(ctx, in.Characters, "wallet", "wallet_journal")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	d.freshen(ctx, chars, "wallet_transactions", "assets")

	owned := int64(g.PLEXOwned)
	earned, err := d.earnings(ctx, chars, within(in.Basis, 30, 365))
	if err != nil {
		return out, err
	}
	for _, c := range chars {
		v, err := storedDoc[float64](ctx, d, c.ID, "wallet")
		if err != nil {
			return out, err
		}
		out.Wallet += v
		assets, err := storedDoc[esidata.Assets](ctx, d, c.ID, "assets")
		if err != nil {
			return out, err
		}
		for _, a := range assets.Items {
			if a.TypeID == market.PLEX {
				owned += a.Quantity
			}
		}
	}
	out.Wallet, out.Reserve = isk(out.Wallet), reserve

	// The price is that of all that is needed: many PLEX cost more than one.
	perMonth := func(accounts int) float64 { return float64(accounts) * float64(plex) * monthDays / float64(days) }
	missing := max(int64(savings)-owned, 0)
	cost, err := d.plexCost(ctx, in.PLEXPrice, max(int64(math.Ceil(perMonth(accounts+in.More))), missing), &out)
	if err != nil {
		return out, err
	}
	monthly := func(accounts int) float64 {
		p := perMonth(accounts)
		return p * cost(int64(math.Ceil(p)))
	}
	out.PLEX.Price = isk(cost(max(1, int64(math.Ceil(perMonth(accounts))), missing)))
	hours := cmp.Or(in.HoursPerWeek, g.HoursPerWeek)

	net, known := 0.0, false
	switch {
	case in.MonthlyIncome != nil:
		net, known = *in.MonthlyIncome, true
		out.Income = &incomeOut{Net: isk(net), Source: "as given"}
	case earned.days >= leastBasis:
		m := monthDays / earned.days
		net, known = (earned.income-earned.spending)*m, true
		out.Income = &incomeOut{Days: math.Round(earned.days*10) / 10, Income: isk(earned.income * m), Spending: isk(earned.spending * m), PLEX: isk(earned.plex * m), Net: isk(net), Source: "wallet journals"}
		out.Assumptions = append(out.Assumptions, "income and spending go on as in the days it is based on; big purchases such as ships or stock lower it, and selling old stock raises it")
	default:
		out.note("the wallet history covers %.0f days, too few to tell the income from; give expected_monthly_income_isk to plan with a number", earned.days)
	}
	perHour := in.PerHour
	if perHour == 0 && known && hours > 0 && net > 0 {
		perHour = net / monthDays * 7 / hours
	}
	if out.Income != nil {
		out.Income.PerHour = isk(perHour)
	}
	need := func(month float64) needISK {
		n := needISK{Day: isk(month / monthDays), Week: isk(month / monthDays * 7), Month: isk(month)}
		if perHour > 0 {
			h := math.Round(n.Week/perHour*10) / 10
			n.Hours = &h
		}
		return n
	}

	left := net
	if accounts > 0 {
		month := monthly(accounts)
		left -= month
		o := &omegaOut{Accounts: accounts, PLEX: plex, Days: days, PerMonth: isk(month), Status: "unknown", needISK: need(month)}
		if known {
			l := isk(left)
			o.Left, o.Status = &l, "covered"
			if left < 0 {
				o.Status = "short"
				run := math.Floor(max(out.Wallet-reserve, 0) / -left * monthDays)
				o.Runway = &run
			}
		}
		out.Omega = o
	}
	if savings > 0 {
		s := &savingsOut{Goal: savings, Owned: owned, Missing: missing, Cost: isk(float64(missing) * cost(missing))}
		s.FromNow = isk(min(max(out.Wallet-reserve, 0), s.Cost))
		rest := s.Cost - s.FromNow
		if rest <= 0 || known && left > 0 {
			days := 0.0
			if rest > 0 {
				days = math.Ceil(rest / left * monthDays)
			}
			s.Days = &days
			if days < 36500 {
				s.Date = d.now().AddDate(0, 0, int(days)).UTC().Format(time.DateOnly)
			}
		}
		out.Savings = s
		out.Assumptions = append(out.Assumptions, "the price of PLEX stays as it is")
	}
	if g.MonthlyIncome > 0 {
		n := need(g.MonthlyIncome)
		out.Goal = &n
		if known {
			ok := net >= g.MonthlyIncome
			out.GoalReached = &ok
		}
	}
	if in.More > 0 {
		each := (monthly(accounts+in.More) - monthly(accounts)) / float64(in.More) // on top of the others
		x := &expandOut{Accounts: in.More, PerMonth: isk(each * float64(in.More)), EachMust: isk(each), Pays: "unknown: what an account of yours earns now is not known"}
		if n := earned.accounts(); known && n > 0 {
			avg := isk(net / float64(n))
			x.Average = &avg
			switch {
			case avg > each:
				x.Pays = "pays for itself if a new account earns as much as yours do now on average; training time, skills and ships come on top"
			default:
				x.Pays = "does not pay for itself at what your accounts earn now on average"
			}
			if left < each*float64(in.More) {
				x.Pays += ". Your current income does not cover it while the new accounts earn nothing"
			}
		}
		out.Expansion = x
	}
	if known {
		for _, n := range []int{30, 90, 180, 365} {
			out.Forecast = append(out.Forecast, forecastOut{n, isk(out.Wallet + left/monthDays*float64(n))})
		}
	}
	if accounts == 0 && savings == 0 && g.MonthlyIncome == 0 {
		out.note("no goal is stored or given; ask the user whether they want to pay Omega with ISK or save PLEX, and store it with set_goals")
	}
	if len(chars) == 1 {
		out.note("only %s's wallet and income count here", security.Sanitize(chars[0].Name))
	}
	return out, nil
}

// earned is what the user's characters really got and spent.
type earned struct {
	days                   float64 // that the history covers, at most those asked for
	income, spending, plex float64
	labels                 map[string]bool
	unlabelled             int
}

// accounts is how many EVE accounts these are, as far as labels tell: a
// character without one counts as an account of its own.
func (e earned) accounts() int { return len(e.labels) + e.unlabelled }

func (d *deps) earnings(ctx context.Context, chars []store.Character, days int) (earned, error) {
	e := earned{labels: map[string]bool{}}
	mine, err := d.ownIDs(ctx)
	if err != nil {
		return e, err
	}
	since := d.now().AddDate(0, 0, -days)
	oldest := d.now()
	for _, c := range chars {
		if l := strings.ToLower(c.AccountLabel); l != "" {
			e.labels[l] = true
		} else {
			e.unlabelled++
		}
		list, begins, err := d.flows(ctx, c, mine, since)
		if err != nil {
			return e, err
		}
		if !begins.IsZero() && begins.Before(oldest) {
			oldest = begins
		}
		for _, f := range list {
			if !f.own {
				income, spending := f.split()
				e.income += income
				e.spending += spending
			}
		}
		txs, err := recordsAs[esidata.Transaction](ctx, d, c.ID, "wallet_transaction", since)
		if err != nil {
			return e, err
		}
		for _, t := range txs {
			if t.IsBuy && t.IsPersonal && t.TypeID == market.PLEX {
				e.plex += t.UnitPrice * float64(t.Quantity)
			}
		}
	}
	e.spending = max(e.spending-e.plex, 0)
	e.days = min(d.now().Sub(oldest).Hours()/24, float64(days))
	return e, nil
}

// plexCost tells what one PLEX costs when so many are bought at once, at most
// most.
func (d *deps) plexCost(ctx context.Context, given float64, most int64, out *planFinancesOut) (func(n int64) float64, error) {
	if given > 0 {
		out.PLEX = plexOut{Price: given, Source: "as given"}
		return func(int64) float64 { return given }, nil
	}
	book, ok := d.booksAt(ctx, jitaHub(), []int32{market.PLEX}, &out.answered)[market.PLEX]
	q := book.Quote()
	if !ok || q.Sell == 0 {
		return nil, userError("EVE did not answer for the price of PLEX; try again in a minute, or give plex_price")
	}
	out.PLEX = plexOut{Price: q.Sell, BuyOrders: q.Buy, Source: "the PLEX market, which is one for all of EVE", AsOf: optionalTime(book.Updated)}
	if f := book.Take(most, false); f.Quantity < most {
		return nil, userErrorf("only %d PLEX are on offer and this takes %d, so what they cost is not known; give plex_price", f.Quantity, most)
	}
	return func(n int64) float64 {
		if f := book.Take(n, false); f.Quantity > 0 {
			return f.Total / float64(f.Quantity)
		}
		return q.Sell
	}, nil
}
