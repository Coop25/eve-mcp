package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/tokens"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
)

type tokenFunc func(ctx context.Context, id int64) (string, error)

func (f tokenFunc) AccessToken(ctx context.Context, _ *accounts.Space, id int64) (string, error) {
	return f(ctx, id)
}

type fixture struct {
	t *testing.T
	*accountstest.Fixture
	sp    *accounts.Space
	st    *store.User // of sp
	w     *Worker
	token tokenFunc

	mu      sync.Mutex
	now     time.Time
	status  int
	expires time.Duration // Expires header relative to now
	reqs    []*http.Request
	delay   time.Duration
	gate    chan struct{}     // when set, answers wait until it is closed
	header  map[string]string // extra response headers
}

func (f *fixture) clock() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }

func (f *fixture) advance(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func (f *fixture) requests(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.HasPrefix(r.URL.Path, path) {
			n++
		}
	}
	return n
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	status, expires, delay, gate := f.status, f.now.Add(f.expires), f.delay, f.gate
	for k, v := range f.header {
		w.Header().Set(k, v)
	}
	f.mu.Unlock()
	time.Sleep(delay)
	if gate != nil {
		<-gate
	}
	w.Header().Set("Expires", expires.Format(http.TimeFormat))
	w.Header().Set("ETag", `"e1"`)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if r.Header.Get("If-None-Match") == `"e1"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	bodies := map[string]string{
		"/characters/7/skills": `{"total_sp":5000000,"unallocated_sp":100,"skills":[
			{"skill_id":3335,"trained_skill_level":5,"active_skill_level":4,"skillpoints_in_skill":1280000},
			{"skill_id":3300,"trained_skill_level":1,"active_skill_level":1,"skillpoints_in_skill":250}]}`,
		"/characters/7/skillqueue": `[{"queue_position":0,"skill_id":3335,"finished_level":5,"start_date":"2026-12-22T11:00:00Z","finish_date":"2026-12-22T15:00:00Z","level_start_sp":1,"level_end_sp":2,"training_start_sp":3},
			{"queue_position":1,"skill_id":3300,"finished_level":2}]`,
		"/characters/7/attributes": `{"charisma":17,"intelligence":18,"memory":19,"perception":27,"willpower":21,"bonus_remaps":1}`,
		"/characters/7":            `{"name":"Zed","corporation_id":98000001,"alliance_id":99000001,"birthday":"2015-01-01T00:00:00Z"}`,
	}
	if r.URL.Path == "/universe/names" {
		var ids []int64
		_ = json.NewDecoder(r.Body).Decode(&ids)
		slices.Sort(ids)
		if !slices.Equal(ids, []int64{98000001, 99000001}) {
			f.t.Errorf("names asked for %v", ids)
		}
		_, _ = w.Write([]byte(`[{"id":98000001,"name":"Corp","category":"corporation"},{"id":99000001,"name":"Alli","category":"alliance"}]`))
		return
	}
	body, ok := bodies[r.URL.Path]
	if !ok {
		f.t.Errorf("unexpected request %s", r.URL.Path)
	}
	_, _ = w.Write([]byte(body))
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, Fixture: accountstest.New(t), now: t0, expires: 2 * time.Minute}
	f.sp = f.Of(f.A)
	f.st = f.sp.Store
	f.token = func(context.Context, int64) (string, error) { return "tok", nil }
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c := esi.NewClient(srv.URL, "ua", nil)
	c.Now = f.clock
	f.w = New(f.Registry, c, tokenFunc(func(ctx context.Context, id int64) (string, error) { return f.token(ctx, id) }), f.clock, t.Logf)
	f.w.endpoints = basicEndpoints
	if err := f.sp.AddCharacter(ctx, store.Character{ID: 7, Name: "Zed", Scopes: perms.Core, TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) tick() { f.w.tick(ctx); f.w.wg.Wait() }

func (f *fixture) state(endpoint string) store.SyncState {
	f.t.Helper()
	s, ok, err := f.st.GetSyncState(ctx, 7, endpoint)
	if err != nil || !ok {
		f.t.Fatalf("no sync state for %s: %v", endpoint, err)
	}
	return s
}

func (f *fixture) status7() string {
	c, err := f.st.GetCharacter(ctx, 7)
	if err != nil {
		f.t.Fatal(err)
	}
	return c.TokenStatus
}

func TestWorker_FirstSyncWritesSkills(t *testing.T) {
	f := setup(t)
	f.tick()
	set, err := f.st.Skills(ctx, 7)
	if err != nil || set.TotalSP != 5000000 || set.UnallocatedSP != 100 || len(set.Rows) != 2 ||
		set.Rows[1] != (store.SkillRow{SkillID: 3335, TrainedLevel: 5, ActiveLevel: 4, SP: 1280000}) || !set.UpdatedAt.Equal(t0) {
		t.Errorf("skills %+v %v", set, err)
	}
	q, _, err := f.st.Queue(ctx, 7)
	if err != nil || len(q) != 2 || q[0].FinishDate == nil || !q[0].FinishDate.Equal(t0.Add(3*time.Hour)) || q[1].FinishDate != nil || q[1].FinishedLevel != 2 || q[0].TrainingStartSP != 3 {
		t.Errorf("queue %+v %v", q, err)
	}
	if a, err := f.st.Attributes(ctx, 7); err != nil || a.Perception != 27 || a.Charisma != 17 || a.Intelligence != 18 || a.Memory != 19 || a.Willpower != 21 {
		t.Errorf("attributes %+v %v", a, err)
	}
	c, _ := f.st.GetCharacter(ctx, 7)
	if c.CorporationID != 98000001 || c.CorporationName != "Corp" || c.AllianceID != 99000001 || c.AllianceName != "Alli" {
		t.Errorf("affiliation %+v", c)
	}
	if s := f.state("skills"); !s.ExpiresAt.Equal(t0.Add(2*time.Minute)) || !s.LastOK.Equal(t0) || s.ETag != `"e1"` || s.Failures != 0 {
		t.Errorf("state %+v", s)
	}
	for _, r := range f.reqs {
		public := r.URL.Path == "/characters/7" || r.URL.Path == "/universe/names"
		if got := r.Header.Get("Authorization"); (got == "") != public {
			t.Errorf("%s: Authorization %q", r.URL.Path, got)
		}
	}
}

func TestWorker_RespectsExpires(t *testing.T) {
	f := setup(t)
	f.tick()
	n := len(f.reqs)
	f.advance(119 * time.Second)
	f.tick()
	if len(f.reqs) != n {
		t.Fatalf("%d requests before Expires", len(f.reqs)-n)
	}
	f.advance(2 * time.Second)
	f.tick()
	if len(f.reqs) == n {
		t.Fatal("no request after Expires")
	}
	for _, r := range f.reqs[n:] {
		if r.Header.Get("If-None-Match") != `"e1"` {
			t.Errorf("%s without If-None-Match", r.URL.Path)
		}
	}
}

func TestWorker_304KeepsData(t *testing.T) {
	f := setup(t)
	f.tick()
	f.advance(3 * time.Minute)
	f.tick()
	set, err := f.st.Skills(ctx, 7)
	if err != nil || len(set.Rows) != 2 {
		t.Errorf("skills %+v %v", set, err)
	}
	if s := f.state("skills"); !s.LastOK.Equal(t0.Add(3*time.Minute)) || !s.ExpiresAt.Equal(t0.Add(5*time.Minute)) || s.ETag != `"e1"` {
		t.Errorf("state %+v", s)
	}
}

func TestWorker_ServerErrorBacksOffWithoutRevoking(t *testing.T) {
	f := setup(t)
	f.status = 503
	for i, wait := range []time.Duration{30, 60, 120, 240, 480, 600, 600} {
		f.tick()
		s := f.state("skills")
		if s.Failures != i+1 || !s.ExpiresAt.Equal(f.now.Add(wait*time.Second)) || s.LastError == "" || !s.LastOK.IsZero() {
			t.Fatalf("failure %d: %+v at %v", i+1, s, f.now)
		}
		f.advance(wait * time.Second)
	}
	if f.status7() != store.TokenOK {
		t.Errorf("status %q", f.status7())
	}
	f.status = 0
	f.tick()
	if s := f.state("skills"); s.Failures != 0 || s.LastError != "" {
		t.Errorf("state after recovery %+v", s)
	}
}

func TestWorker_403MarksMissingScopes(t *testing.T) {
	f := setup(t)
	f.status = 403
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "affiliation"); err == nil || f.status7() != store.TokenOK {
		t.Fatalf("public endpoint: err %v, status %q", err, f.status7())
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "skills"); err == nil || f.status7() != store.TokenMissingScopes {
		t.Fatalf("err %v, status %q", err, f.status7())
	}
	n := len(f.reqs)
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if len(f.reqs) != n {
		t.Error("403 is retried at once")
	}
}

func TestWorker_SkipsRevokedCharacter(t *testing.T) {
	f := setup(t)
	if err := f.st.ChangeTokenStatus(ctx, 7, []byte{1}, store.TokenOK, store.TokenRevoked); err != nil {
		t.Fatal(err)
	}
	f.tick()
	_ = f.w.SyncNow(ctx, f.sp, 7)
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if len(f.reqs) != 0 {
		t.Errorf("%d requests", len(f.reqs))
	}
}

func TestWorker_RevokedDuringSyncStopsRound(t *testing.T) {
	f := setup(t)
	calls := 0
	f.token = func(context.Context, int64) (string, error) { calls++; return "", tokens.ErrRevoked }
	if err := f.w.SyncNow(ctx, f.sp, 7); !errors.Is(err, tokens.ErrRevoked) {
		t.Fatalf("err = %v", err)
	}
	if calls != 1 || len(f.reqs) != 0 {
		t.Errorf("%d token calls, %d requests", calls, len(f.reqs))
	}
}

func TestWorker_SkipsEndpointWithoutScope(t *testing.T) {
	f := setup(t)
	if err := f.st.UpsertCharacter(ctx, store.Character{ID: 7, Name: "Zed", Scopes: []string{"esi-skills.read_skillqueue.v1"}, TokenStatus: store.TokenMissingScopes, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if f.requests("/characters/7/skillqueue") != 1 || f.requests("/characters/7/skills") != 0 || f.requests("/characters/7/attributes") != 0 {
		t.Errorf("requests %d %d %d", f.requests("/characters/7/skillqueue"), f.requests("/characters/7/skills"), f.requests("/characters/7/attributes"))
	}
}

func TestWorker_EnsureFreshFetchesOnlyWhenDue(t *testing.T) {
	f := setup(t)
	f.delay = 20 * time.Millisecond
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := f.w.EnsureFresh(ctx, f.sp, 7, "skills"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(f.reqs); n != 1 {
		t.Fatalf("%d requests for concurrent readers, want 1", n)
	}
	f.advance(3 * time.Minute)
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "skills"); err != nil || len(f.reqs) != 2 {
		t.Fatalf("stale: %d requests, %v", len(f.reqs), err)
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "nope"); err == nil {
		t.Error("unknown endpoint accepted")
	}
}

// While ESI is limiting us a reader gets its stored data at once.
func TestWorker_PausedClientIsNotWaitedFor(t *testing.T) {
	f := setup(t)
	f.status = 420
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	n := len(f.reqs)
	start := time.Now()
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "attributes"); !errors.Is(err, ErrPaused) {
		t.Errorf("err = %v", err)
	}
	if len(f.reqs) != n || time.Since(start) > 5*time.Second {
		t.Error("called or waited for a paused client")
	}
	if _, ok, _ := f.st.GetSyncState(ctx, 7, "attributes"); ok {
		t.Error("a pause was recorded as a failure")
	}
}

func TestWorker_PastExpiresDoesNotHammer(t *testing.T) {
	f := setup(t)
	f.expires = -time.Hour
	f.tick()
	n := len(f.reqs)
	f.advance(time.Second)
	f.tick()
	if len(f.reqs) != n {
		t.Error("asked again after one second")
	}
}

func TestWorker_RunStopsOnCancel(t *testing.T) {
	f := setup(t)
	c, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- f.w.Run(c) }()
	deadline := time.Now().Add(5 * time.Second)
	for f.requests("/characters/7/skills") == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.requests("/characters/7/skills") == 0 {
		t.Error("Run never synced")
	}
}

// A reader's time budget also covers waiting for a fetch someone else started.
func TestWorker_ReaderBudgetCoversWaitingForTheLock(t *testing.T) {
	f := setup(t)
	f.delay = 3 * time.Second
	started := make(chan struct{})
	go func() { close(started); _ = f.w.EnsureFresh(ctx, f.sp, 7, "skills") }()
	<-started
	for f.requests("/characters/7/skills") == 0 {
		time.Sleep(time.Millisecond)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := f.w.EnsureFresh(short, f.sp, 7, "skills")
	if waited := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || waited > time.Second {
		t.Errorf("waited %v, err %v", waited, err)
	}
}

// The affiliation sync makes two calls; a pause caused by the first must not
// make the second sleep through it.
func TestWorker_PauseBetweenAffiliationCalls(t *testing.T) {
	f := setup(t)
	f.header = map[string]string{"X-ESI-Error-Limit-Remain": "2", "X-ESI-Error-Limit-Reset": "5"}
	start := time.Now()
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "affiliation"); !errors.Is(err, ErrPaused) || time.Since(start) > 2*time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
	if s, _, _ := f.st.GetSyncState(ctx, 7, "affiliation"); s.Failures != 0 {
		t.Errorf("a pause counted as a failure: %+v", s)
	}
}

func TestWorker_MissingScopesClearsWhenESIAcceptsAgain(t *testing.T) {
	f := setup(t)
	f.status = 403
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "attributes")
	f.status = 0
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skillqueue")
	if f.status7() != store.TokenMissingScopes {
		t.Fatalf("another endpoint's success cleared the status: %q", f.status7())
	}
	f.advance(time.Minute)
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if f.status7() != store.TokenMissingScopes {
		t.Fatal("cleared while attributes is still refused")
	}
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "attributes")
	if f.status7() != store.TokenOK {
		t.Errorf("status %q after every endpoint works again", f.status7())
	}
}

func TestWorker_MissingScopesStaysWhenAScopeWasNotGranted(t *testing.T) {
	f := setup(t)
	c := store.Character{ID: 7, Name: "Zed", Scopes: perms.Core[:15], TokenStatus: store.TokenMissingScopes, RefreshTokenEnc: []byte{1}}
	if err := f.st.UpsertCharacter(ctx, c); err != nil {
		t.Fatal(err)
	}
	f.status = 403
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	f.status = 0
	f.advance(time.Minute)
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if f.status7() != store.TokenMissingScopes {
		t.Errorf("status %q", f.status7())
	}
}

// A 403 for the old token must not mark a character authorized again since.
func TestWorker_Stale403DoesNotOverwriteReauth(t *testing.T) {
	for _, status := range []string{store.TokenOK, store.TokenRevoked} {
		f := setup(t)
		f.status, f.delay = 403, 200*time.Millisecond
		done := make(chan struct{})
		go func() { defer close(done); _ = f.w.EnsureFresh(ctx, f.sp, 7, "skills") }()
		for f.requests("/characters/7/skills") == 0 {
			time.Sleep(time.Millisecond)
		}
		c := store.Character{ID: 7, Name: "Zed", Scopes: perms.Core, TokenStatus: status, RefreshTokenEnc: []byte{2}}
		if err := f.st.UpsertCharacter(ctx, c); err != nil {
			t.Fatal(err)
		}
		<-done
		if f.status7() != status {
			t.Errorf("status %q, want %q", f.status7(), status)
		}
	}
}

// A user with many characters must not hold up the others.
func TestWorker_TakesTurns(t *testing.T) {
	f := setup(t)
	f.status = 404 // the bodies do not matter
	for id := int64(100); id < 110; id++ {
		if err := f.sp.AddCharacter(ctx, store.Character{ID: id, Name: "Many", Scopes: perms.Core, TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
			t.Fatal(err)
		}
	}
	err := f.Of(f.B).AddCharacter(ctx, store.Character{ID: 900, Name: "One", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	due, err := f.w.due(ctx)
	if err != nil || len(due) != 45 {
		t.Fatalf("%d due, %v", len(due), err)
	}
	if i := slices.IndexFunc(due, func(j job) bool { return j.charID == 900 }); i > 1 {
		t.Errorf("the other user's only character comes %dth", i+1)
	}
}

// Nothing a request brings back is written once its user is stopped.
func TestWorker_StopsWhenStopped(t *testing.T) {
	for name, stop := range map[string]func(f *fixture) error{
		"suspend": func(f *fixture) error { return f.Suspend(ctx, f.A.ID) },
		"cut-off": func(f *fixture) error { return f.CutOff(ctx, true) },
		"remove":  func(f *fixture) error { return f.Remove(ctx, f.A.ID) },
	} {
		f := setup(t)
		gate := make(chan struct{}) // holds the answer back until the user is stopped
		f.gate = gate
		done := make(chan error, 1)
		go func() { done <- f.w.EnsureFresh(ctx, f.sp, 7, "skills") }()
		for f.requests("/characters/7/skills") == 0 {
			time.Sleep(time.Millisecond)
		}
		err := stop(f)
		close(gate)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; err == nil {
			t.Errorf("%s: the fetch went on", name)
		}
		if _, err := f.st.Skills(ctx, 7); name != "remove" && !errors.Is(err, store.ErrNotFound) { // removed: there is no file to look in
			t.Errorf("%s: skills written, %v", name, err)
		}
		if _, ok, _ := f.st.GetSyncState(ctx, 7, "skills"); ok {
			t.Errorf("%s: sync state written", name)
		}
		n := f.requests("/")
		f.tick()
		if err := f.w.SyncNow(ctx, f.sp, 7); err == nil || f.requests("/") != n {
			t.Errorf("%s: still syncing, %v", name, err)
		}
	}
}

func TestWorker_OtherUsersCharacter(t *testing.T) {
	f := setup(t)
	b := f.Of(f.B)
	if err := f.w.EnsureFresh(ctx, b, 7, "skills"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("EnsureFresh: %v", err)
	}
	if err := f.w.SyncNow(ctx, b, 7); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SyncNow: %v", err)
	}
	if n := f.requests("/"); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// What ESI limits for one character holds up neither its other data nor others.
func TestWorker_LimitedCharacterWaitsAlone(t *testing.T) {
	f := setup(t)
	f.status, f.header = 429, map[string]string{"Retry-After": "90", "X-Ratelimit-Group": "char-detail"}
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	f.status, f.header = 0, nil
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "attributes"); err != nil {
		t.Errorf("another group: %v", err)
	}
	f.advance(Backoff(1))
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "skills"); !errors.Is(err, ErrPaused) {
		t.Errorf("err = %v", err)
	}
	if s := f.state("skills"); s.Failures != 1 || !s.ExpiresAt.Equal(t0.Add(90*time.Second)) {
		t.Errorf("state %+v", s)
	}
}
