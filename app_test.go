package main

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func item(day, repo, sku string, min, price float64) UsageItem {
	return UsageItem{Date: day + "T00:00:00Z", Product: "Actions", SKU: sku, UnitType: "Minutes", Quantity: min, PricePerUnit: price, GrossAmount: min * price, RepositoryName: repo}
}

func usd(f float64) float64 { return math.Round(f*1000) / 1000 }

func TestRecord(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	s := &State{Months: map[string][]UsageItem{}}
	poll := func(now time.Time, public map[string]time.Time, items ...UsageItem) []Change {
		c := s.Record("2026-01", items, now, s.SetPublic(public, now))
		s.LastPoll = now
		return c
	}
	used := func() float64 { return usd(Summarize("2026-01", s, nil, 12, t0).Used) }
	day, old := "2026-01-05", t0.AddDate(-1, 0, 0)
	pub := map[string]time.Time{"open": old}

	if c := poll(t0, pub, item(day, "open", "Linux", 100, .01), item(day, "me/a", "Linux", 5, .01)); len(c) != 0 {
		t.Fatalf("the baseline must not count as a change: %v", c)
	}
	if used() != .05 {
		t.Fatalf("used %v", used())
	}
	t1 := t0.Add(5 * time.Minute)
	c := poll(t1, pub, item(day, "open", "Linux", 100, .01), item(day, "a", "Linux", 7, .01))
	if len(c) != 1 || c[0].From != 5 || c[0].To != 7 || c[0].Repo != "a" || c[0].PreviousPoll != t0 || c[0].SeenAt != t1 {
		t.Fatalf("unexpected changes: %+v", c)
	}
	// a becomes public: what it used so far still counts, and so does usage that shows up late
	pub["a"] = old
	poll(t0.Add(10*time.Minute), pub, item(day, "open", "Linux", 100, .01), item(day, "a", "Linux", 10, .01))
	if used() != .1 {
		t.Fatalf("usage from the private time must count, used %v", used())
	}
	// later usage is free, and so is a repository that was created as public
	pub["new"] = t0.Add(2 * time.Hour)
	poll(t0.Add(3*time.Hour), pub, item(day, "open", "Linux", 100, .01), item(day, "a", "Linux", 50, .01), item(day, "new", "Linux", 9, .01))
	if used() != .1 {
		t.Fatalf("public usage counted, used %v", used())
	}
	// open becomes private: only the new minutes count
	delete(pub, "open")
	poll(t0.Add(4*time.Hour), pub, item(day, "open", "Linux", 120, .01), item(day, "a", "Linux", 50, .01), item(day, "new", "Linux", 9, .01))
	if used() != .3 {
		t.Fatalf("used %v", used())
	}
}

func TestSummarize(t *testing.T) {
	now := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	storage := UsageItem{Date: "2026-01-05", Product: "Actions", UnitType: "GigabyteHours", GrossAmount: 99, RepositoryName: "a"}
	s := &State{Months: map[string][]UsageItem{}}
	items := []UsageItem{item("2026-01-05", "a", "Linux", 1000, .006), item("2026-01-06", "open", "Linux", 100, .01), item("2026-01-07", "open", "Linux", 100, .01), storage}
	s.Record("2026-01", items, now, s.SetPublic(map[string]time.Time{"open": {}}, now))

	r := Summarize("2026-01", s, nil, 12, now)
	if usd(r.Used) != 6 || usd(r.Percent) != 50 || usd(r.Free) != 2 || r.LimitReached {
		t.Fatalf("public usage or storage counted: %+v", r)
	}
	if usd(r.Projected) != 18.6 { // 6 USD in 10 of 31 days
		t.Fatalf("projected %v", r.Projected)
	}
	// a correction counts the earliest usage first
	r = Summarize("2026-01", s, map[string]float64{"2026-01/open": 1.5}, 7.5, now)
	if usd(r.Used) != 7.5 || usd(r.Free) != .5 || usd(r.FreeMinutes) != 50 || !r.LimitReached || r.Projected != 0 {
		t.Fatalf("correction: %+v", r)
	}
	if r.Days[0].Day != "2026-01-07" || usd(r.Days[0].Used) != .5 || usd(r.Days[1].Used) != 1 {
		t.Fatalf("correction by day: %+v", r.Days)
	}
	if p := Summarize("2025-12", s, nil, 12, now).Projected; p != 0 {
		t.Fatalf("a past month has no projection, got %v", p)
	}
}

func TestParseCounted(t *testing.T) {
	c, err := parseCounted(" 2026-12/a=3.38, 2026-11/b=1 ")
	if err != nil || len(c) != 2 || c["2026-12/a"] != 3.38 {
		t.Fatal(c, err)
	}
	if c, err := parseCounted(""); err != nil || len(c) != 0 {
		t.Fatal(c, err)
	}
	for _, bad := range []string{"a=1", "2026-12/a", "2026-12/a=x", "2026-12/a=-1", "2026-13/a=1", "2026-12/a=NaN"} {
		if _, err := parseCounted(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The first release kept no record of free usage. Its state must load as a new baseline.
func TestOldState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte(`{"lastPoll":"2026-01-05T10:00:00Z","months":{"2026-01":[]},"changes":null,"public":{"open":true}}`), 0o600)
	s, err := loadState(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 5, 11, 0, 0, 0, time.UTC)
	c := s.Record("2026-01", []UsageItem{item("2026-01-05", "open", "Linux", 10, .01)}, now, s.SetPublic(map[string]time.Time{"open": {}}, now))
	if len(c) != 0 || Summarize("2026-01", s, nil, 12, now).Used != 0 {
		t.Fatal("old state is not a baseline")
	}
}

func TestMonthsToPoll(t *testing.T) {
	m := monthsToPoll(time.Date(2027, 1, 1, 0, 5, 0, 0, time.UTC))
	if len(m) != 2 || m[0].Format("2006-01") != "2026-12" || m[1].Format("2006-01") != "2027-01" {
		t.Fatal(m)
	}
	if m := monthsToPoll(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)); len(m) != 1 || m[0].Month() != 12 {
		t.Fatal(m)
	}
}

func TestPollAndPage(t *testing.T) {
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("token missing")
		}
		switch {
		case fail:
			w.Header().Set("X-Accepted-GitHub-Permissions", "plan=read")
			http.Error(w, `{"message":"Not Found"}`, 404)
		case strings.HasSuffix(r.URL.Path, "/repos"):
			w.Write([]byte(`[{"name":"open","private":false}]`))
		default:
			w.Write([]byte(`{"usageItems":[{"date":"2026-12-30T00:00:00Z","product":"actions","sku":"Actions Linux","quantity":100,"unitType":"minutes","grossAmount":0.6,"repositoryName":"me/<closed>"}]}`))
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	st, _ := loadState(path)
	a := &App{github: &GitHub{srv.URL, "me", "secret", srv.Client()}, interval: time.Minute, path: path, included: 12, loc: time.UTC, state: st}
	a.tmpl = parseTemplates(a)
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	if err := a.poll(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if st, err := loadState(path); err != nil || len(st.PublicSince) != 1 || len(st.Months["2026-12"]) != 1 {
		t.Fatalf("state not kept: %+v %v", st, err)
	}
	fail = true
	if err := a.poll(context.Background(), now); err == nil || !strings.Contains(err.Error(), "plan=read") {
		t.Fatalf("error should name the permission: %v", err)
	}
	for _, p := range []string{"/?month=2026-12", "/design", "/ds.css", "/healthz", "/api/state"} {
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if strings.HasPrefix(p, "/?") && (!strings.Contains(w.Body.String(), "&lt;closed&gt;") || !strings.Contains(w.Body.String(), "plan=read")) {
			t.Fatal("page lacks the repository or the error")
		}
	}
}
