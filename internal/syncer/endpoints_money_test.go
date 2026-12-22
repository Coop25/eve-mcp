package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/store"
)

// eve answers these paths, the query included, and 404 for others. It returns
// what was asked.
func (f *fixture) eve(answers map[string]string) *[]string {
	var asked []string
	f.api(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		asked = append(asked, r.URL.RequestURI())
		body, ok := answers[r.URL.RequestURI()]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(body))
	})
	return &asked
}

func (f *fixture) syncMoney(name string) {
	f.t.Helper()
	f.w.endpoints = moneyEndpoints
	f.sync(name)
}

func (f *fixture) records(kind string) []store.Record {
	f.t.Helper()
	l, err := f.st.Records(ctx, 7, kind, time.Time{}, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

type types map[int32]store.RefType

func (t types) TypeByID(_ context.Context, id int32) (store.RefType, bool, error) {
	v, ok := t[id]
	return v, ok, nil
}

func TestAssets_PagesAndNames(t *testing.T) {
	f := setup(t)
	f.w.Types = types{10: {CategoryID: categoryShip}, 11: {CategoryID: 2, GroupID: 448}, 12: {CategoryID: 7}, 13: {CategoryID: 9}}
	var lists [][]int64
	gone := int64(103)
	nameStatus := 0
	f.api(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var ids []int64
			_ = json.NewDecoder(r.Body).Decode(&ids)
			lists = append(lists, ids)
			if nameStatus != 0 {
				w.WriteHeader(nameStatus)
				return
			}
			if slices.Contains(ids, gone) {
				w.WriteHeader(404)
				return
			}
			var out []map[string]any
			for _, id := range ids {
				n := fmt.Sprintf("Name %d", id)
				if id == 102 {
					n = "None"
				}
				out = append(out, map[string]any{"item_id": id, "name": n})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		w.Header().Set("X-Pages", "2")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"item_id":103,"type_id":10,"quantity":1,"location_id":60000001,"location_type":"station","location_flag":"Hangar","is_singleton":true},
				{"item_id":104,"type_id":12,"quantity":1,"location_id":101,"location_type":"item","location_flag":"HiSlot0","is_singleton":true},
				{"item_id":105,"type_id":13,"quantity":1,"location_id":101,"location_type":"item","location_flag":"Cargo","is_singleton":true,"is_blueprint_copy":true},
				{"item_id":106,"type_id":99,"quantity":1,"location_id":60000001,"location_type":"station","location_flag":"Hangar","is_singleton":true}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"item_id":101,"type_id":10,"quantity":1,"location_id":60000001,"location_type":"station","location_flag":"Hangar","is_singleton":true},
			{"item_id":102,"type_id":11,"quantity":1,"location_id":101,"location_type":"item","location_flag":"Cargo","is_singleton":true},
			{"item_id":107,"type_id":10,"quantity":5,"location_id":102,"location_type":"item","location_flag":"Unlocked","is_singleton":false}]`))
	})
	f.syncMoney("assets")
	a := document[esidata.Assets](f, "assets")
	if len(a.Items) != 7 || len(a.Names) != 1 || a.Names[101] != "Name 101" {
		t.Fatalf("%+v", a)
	}
	if i := a.Items[5]; i.ItemID != 105 || i.BlueprintCopy == nil || !*i.BlueprintCopy || a.Items[0].BlueprintCopy != nil {
		t.Errorf("blueprint copy: %+v", i)
	}
	if !slices.Equal(lists[0], []int64{101, 102, 103}) {
		t.Errorf("asked for the names of %v", lists[0])
	}
	nameStatus = 500
	f.advance(time.Hour)
	f.syncMoney("assets")
	if a := document[esidata.Assets](f, "assets"); a.Names[101] != "Name 101" {
		t.Errorf("names were lost when EVE did not answer: %+v", a.Names)
	}
}

func TestTransactions_WalkBackToWhatIsKnown(t *testing.T) {
	f := setup(t)
	tx := func(ids ...int) string {
		var l []string
		for _, id := range ids {
			l = append(l, fmt.Sprintf(`{"transaction_id":%d,"date":"2026-12-22T10:00:00Z","type_id":34,"quantity":10,"unit_price":5.5,"is_buy":true,"is_personal":true,"client_id":9,"location_id":60000001,"journal_ref_id":1}`, id))
		}
		return "[" + strings.Join(l, ",") + "]"
	}
	const path = "/characters/7/wallet/transactions"
	answers := map[string]string{path: tx(9, 8), path + "?from_id=8": tx(7, 6)}
	asked := f.eve(answers)
	f.w.endpoints = moneyEndpoints
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "wallet_transactions"); err == nil {
		t.Fatal("no error for a page that failed")
	}
	if n := len(f.records("wallet_transaction")); n != 0 {
		t.Fatalf("half a walk stored %d, so the rest would never be fetched", n)
	}
	answers[path+"?from_id=6"] = tx()
	f.advance(time.Hour)
	f.syncMoney("wallet_transactions")
	if n := len(f.records("wallet_transaction")); n != 4 {
		t.Fatalf("%d records", n)
	}
	*asked = nil
	answers[path] = tx(11, 10, 9)
	f.advance(2 * time.Hour)
	f.syncMoney("wallet_transactions")
	if n := len(f.records("wallet_transaction")); n != 6 || !slices.Equal(*asked, []string{path}) {
		t.Errorf("%d records after asking %v", n, *asked)
	}
}

// EVE does not say when an order was cancelled: one that shows up later was
// just now, but of those there from the start only the day of issue is known.
func TestOrderHistory_WhenItEnded(t *testing.T) {
	f := setup(t)
	const path = "/characters/7/orders/history"
	order := func(id int, state, issued string, days int) string {
		return fmt.Sprintf(`{"order_id":%d,"state":%q,"issued":"2026-12-%sT00:00:00Z","duration":%d,"type_id":34,"price":5,"volume_remain":1,"volume_total":2,"location_id":1,"region_id":1,"range":"region","is_corporation":false}`, id, state, issued, days)
	}
	old := order(1, "expired", "01", 3) + "," + order(2, "cancelled", "20", 90)
	answers := map[string]string{path: "[" + old + "]"}
	f.eve(answers)
	f.syncMoney("order_history")
	f.advance(48 * time.Hour)
	later := f.clock()
	f.mu.Lock()
	answers[path] = "[" + old + "," + order(3, "cancelled", "19", 90) + "]"
	f.mu.Unlock()
	f.syncMoney("order_history")
	want := map[int64]time.Time{1: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), 2: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), 3: later}
	l := f.records("order_history")
	for _, r := range l {
		if !r.At.Equal(want[r.ID]) {
			t.Errorf("%d ended %v, want %v", r.ID, r.At, want[r.ID])
		}
	}
	if len(l) != 3 {
		t.Errorf("%d records", len(l))
	}
}

func contractJSON(id int, kind, status string) string {
	return fmt.Sprintf(`{"contract_id":%d,"type":%q,"status":%q,"availability":"public","issuer_id":7,"issuer_corporation_id":98000001,"assignee_id":0,"acceptor_id":0,
		"for_corporation":false,"price":100,"date_issued":"2026-12-%02dT00:00:00Z","date_expired":"2026-12-30T00:00:00Z"}`, id, kind, status, id)
}

func TestContracts_StateChangesAndItemsOnce(t *testing.T) {
	f := setup(t)
	const path = "/characters/7/contracts"
	answers := map[string]string{
		path:              "[" + contractJSON(1, "item_exchange", "outstanding") + "," + contractJSON(2, "auction", "outstanding") + "," + contractJSON(3, "courier", "outstanding") + "]",
		path + "/1/items": `[{"record_id":1,"type_id":34,"quantity":10,"is_included":true,"is_singleton":false}]`,
	}
	asked := f.eve(answers)
	f.syncMoney("contracts") // the 404 for the items of 2 is no failure
	if want := []string{path, path + "/2/items", path + "/1/items"}; !slices.Equal(*asked, want) {
		t.Errorf("asked %v", *asked)
	}
	if items, ok, err := ContractItems(ctx, f.st, 7, 1); err != nil || !ok || len(items) != 1 || items[0].Quantity != 10 {
		t.Errorf("%v %v %v", items, ok, err)
	}
	if _, ok, err := ContractItems(ctx, f.st, 7, 2); ok || err != nil {
		t.Errorf("items nobody saw: %v %v", ok, err)
	}
	*asked = nil
	answers[path] = "[" + contractJSON(1, "item_exchange", "finished") + "," + contractJSON(2, "auction", "outstanding") + "]"
	f.advance(time.Hour)
	f.syncMoney("contracts")
	var c esidata.Contract
	r, err := f.st.Record(ctx, 7, "contract", 1)
	if err == nil {
		err = json.Unmarshal(r.Body, &c)
	}
	if err != nil || c.Status != "finished" || len(f.records("contract")) != 3 || !slices.Equal(*asked, []string{path}) {
		t.Errorf("%v %+v after %v", err, c, *asked)
	}
	if ids := document[[]int64](f, "contracts"); !slices.Equal(ids, []int64{1, 2}) {
		t.Errorf("listed %v", ids)
	}
	answers[path+"/2/items"] = `[]`
	f.advance(25 * time.Hour)
	f.syncMoney("contracts")
	if _, ok, _ := ContractItems(ctx, f.st, 7, 2); !ok {
		t.Error("what was refused is not tried again a day later")
	}
}

func TestContracts_NotTooManyItemsAtOnce(t *testing.T) {
	f := setup(t)
	var list []string
	for i := range maxContractItems + 5 {
		list = append(list, strings.Replace(contractJSON(1, "auction", "finished"), `"contract_id":1`, fmt.Sprintf(`"contract_id":%d`, 100+i), 1))
	}
	answers := map[string]string{"/characters/7/contracts": "[" + strings.Join(list, ",") + "]"}
	for i := range maxContractItems + 5 {
		answers[fmt.Sprintf("/characters/7/contracts/%d/items", 100+i)] = "[]"
	}
	f.eve(answers)
	f.syncMoney("contracts")
	if n := len(f.records("contract_items")); n != maxContractItems {
		t.Errorf("%d", n)
	}
	f.advance(time.Hour)
	f.syncMoney("contracts")
	if n := len(f.records("contract_items")); n != maxContractItems+5 {
		t.Errorf("%d the second time", n)
	}
}

type prices struct {
	m   map[int32]float64
	err error
}

func (p *prices) Averages(context.Context) (map[int32]float64, error) { return p.m, p.err }

func TestNetWorth_OneRecordADay(t *testing.T) {
	f := setup(t)
	order := func(rest string) string {
		return `{"order_id":1,"type_id":34,"price":7,"volume_remain":10,"volume_total":20,"issued":"2026-12-01T00:00:00Z","duration":90,"location_id":1,"region_id":1,"range":"region",` + rest + `}`
	}
	answers := map[string]string{
		"/characters/7/wallet": "1000.5",
		"/characters/7/assets": `[{"item_id":1,"type_id":34,"quantity":100,"location_id":60000001,"location_type":"station","location_flag":"Hangar","is_singleton":false},
			{"item_id":2,"type_id":35,"quantity":1,"location_id":60000001,"location_type":"station","location_flag":"Hangar","is_singleton":true,"is_blueprint_copy":true}]`,
		"/characters/7/orders":              "[" + order(`"is_corporation":false`) + "," + order(`"is_corporation":false,"is_buy_order":true,"escrow":300`) + "," + order(`"is_corporation":true`) + "]",
		"/characters/7/contracts":           "[" + contractJSON(1, "item_exchange", "outstanding") + "," + contractJSON(2, "item_exchange", "finished") + "," + contractJSON(3, "auction", "outstanding") + "]",
		"/characters/7/contracts/1/items":   `[{"record_id":1,"type_id":34,"quantity":10,"is_included":true},{"record_id":2,"type_id":35,"quantity":1,"is_included":false},{"record_id":3,"type_id":35,"quantity":1,"raw_quantity":-2,"is_included":true}]`,
		"/characters/7/contracts/2/items":   `[{"record_id":1,"type_id":34,"quantity":999,"is_included":true}]`,
		"/characters/7/wallet/journal":      "[]",
		"/characters/7/wallet/transactions": "[]",
		"/characters/7/orders/history":      "[]",
	}
	f.eve(answers)
	f.w.endpoints = moneyEndpoints
	f.syncMoney("net_worth")
	f.syncMoney("wallet")
	p := &prices{}
	for _, f.w.Prices = range []Prices{nil, p} { // no market, no prices
		f.advance(time.Hour)
		if err := f.w.SyncNow(ctx, f.sp, 7); err != nil {
			t.Fatal(err)
		}
		if len(f.records("net_worth")) != 0 {
			t.Fatal("recorded without prices")
		}
	}
	p.err = errors.New("no market")
	f.advance(time.Hour)
	if err := f.w.SyncNow(ctx, f.sp, 7); err == nil || len(f.records("net_worth")) != 0 {
		t.Fatalf("%v", err)
	}
	p.m, p.err = map[int32]float64{34: 5, 35: 1e9}, nil
	sum := func() (n esidata.NetWorth) {
		t.Helper()
		f.advance(time.Hour)
		if err := f.w.SyncNow(ctx, f.sp, 7); err != nil {
			t.Fatal(err)
		}
		l := f.records("net_worth")
		if len(l) == 0 || l[0].ID != Day(f.clock()) {
			t.Fatalf("%+v", l)
		}
		_ = json.Unmarshal(l[0].Body, &n)
		return n
	}
	want := esidata.NetWorth{Total: 1920.5, Wallet: 1000.5, Assets: 500, SellOrders: 70, BuyEscrow: 300, Contracts: 50, BlueprintCopies: 2, UnknownContracts: 1}
	if got := sum(); got != want {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	answers["/characters/7/wallet"] = "2000.5"
	if got := sum(); got.Wallet != 2000.5 || len(f.records("net_worth")) != 1 {
		t.Errorf("the last of the day does not win: %+v", got)
	}
	f.advance(24 * time.Hour)
	sum()
	if n := len(f.records("net_worth")); n != 2 {
		t.Errorf("%d records on the second day", n)
	}
	f.advance(24 * time.Hour)
	f.syncMoney("net_worth") // alone, so the rest is from yesterday
	if n := len(f.records("net_worth")); n != 2 {
		t.Error("yesterday's data was recorded as today's")
	}
}

func TestJournal_Decodes(t *testing.T) {
	f := setup(t)
	f.eve(map[string]string{"/characters/7/wallet/journal": `[{"id":14,"date":"2026-12-22T11:00:00Z","ref_type":"player_donation","amount":-500.25,"balance":1.5,"description":"d","reason":"thanks","first_party_id":7,"second_party_id":8},
		{"id":15,"date":"2026-12-22T11:30:00Z","ref_type":"something_new","description":""}]`})
	f.syncMoney("wallet_journal")
	var e esidata.JournalEntry
	l := f.records("wallet_journal")
	if len(l) != 2 || json.Unmarshal(l[1].Body, &e) != nil || e.Amount != -500.25 || e.SecondPartyID != 8 || *e.Balance != 1.5 {
		t.Errorf("%+v %+v", l, e)
	}
}
