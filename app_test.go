package main

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func item(day, repo, sku string, min, price float64) UsageItem {
	return UsageItem{Date: day + "T00:00:00Z", Product: "Actions", SKU: sku, UnitType: "Minutes", Quantity: min, PricePerUnit: price, GrossAmount: min * price, RepositoryName: repo}
}

func TestRecord(t *testing.T) {
	s := &State{Months: map[string][]UsageItem{}}
	t0 := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	if c := s.Record("2026-01", []UsageItem{item("2026-01-05", "me/a", "Linux", 5, .006)}, t0); len(c) != 0 {
		t.Fatalf("the baseline must not count as a change: %v", c)
	}
	s.LastPoll = t0
	t1 := t0.Add(5 * time.Minute)
	c := s.Record("2026-01", []UsageItem{item("2026-01-05", "me/a", "Linux", 7, .006), item("2026-01-05", "b", "macOS", 1, .062)}, t1)
	if len(c) != 2 || c[0].From != 5 || c[0].To != 7 || c[0].Repo != "a" || c[0].PreviousPoll != t0 || c[0].SeenAt != t1 {
		t.Fatalf("unexpected changes: %+v", c)
	}
	s.LastPoll = t1
	if c := s.Record("2026-01", s.Months["2026-01"], t1); len(c) != 0 {
		t.Fatalf("same report, but changes: %v", c)
	}
}

func TestSummarize(t *testing.T) {
	storage := UsageItem{Date: "2026-01-05", Product: "Actions", UnitType: "GigabyteHours", GrossAmount: 99, RepositoryName: "a"}
	now := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	s := Summarize("2026-01", []UsageItem{item("2026-01-05", "a", "Linux", 1000, .006), item("2026-01-06", "open", "macOS", 100, .062), storage}, map[string]bool{"open": true}, 12, now)
	if math.Abs(s.Used-6) > 1e-9 || math.Abs(s.Percent-50) > 1e-9 || math.Abs(s.Free-6.2) > 1e-9 {
		t.Fatalf("public usage or storage counted: %+v", s)
	}
	if math.Abs(s.Projected-18.6) > 1e-9 { // 6 USD in 10 of 31 days
		t.Fatalf("projected %v", s.Projected)
	}
	if p := Summarize("2025-12", nil, nil, 12, now).Projected; p != 0 {
		t.Fatalf("a past month has no projection, got %v", p)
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
	if st, err := loadState(path); err != nil || !st.Public["open"] || len(st.Months["2026-12"]) != 1 {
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
