package main

import (
	"context"
	"fmt"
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

func round(f float64) float64 { return math.Round(f*1000) / 1000 }

func TestRecord(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	s := &State{Months: map[string][]UsageItem{}}
	poll := func(now time.Time, public map[string]time.Time, items ...UsageItem) []Change {
		c := s.Record("2026-01", items, now, s.SetPublic(public, now))
		s.LastPoll = now
		return c
	}
	used := func() float64 { return round(Summarize("2026-01", s, nil, 12, t0).Used) }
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
	if round(r.Used) != 6 || round(r.Percent) != 50 || round(r.Free) != 2 || r.LimitReached {
		t.Fatalf("public usage or storage counted: %+v", r)
	}
	if round(r.Projected) != 18.6 { // 6 USD in 10 of 31 days
		t.Fatalf("projected %v", r.Projected)
	}
	// a correction counts the earliest usage first
	r = Summarize("2026-01", s, map[string]float64{"2026-01/open": 1.5}, 7.5, now)
	if round(r.Used) != 7.5 || round(r.Free) != .5 || round(r.FreeMinutes) != 50 || !r.LimitReached || r.Projected != 0 {
		t.Fatalf("correction: %+v", r)
	}
	if r.Days[0].Day != "2026-01-07" || round(r.Days[0].Used) != .5 || round(r.Days[1].Used) != 1 {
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
	for _, p := range []string{"/?month=2026-12", "/design", "/ds.css", "/chart.js", "/icon.svg", "/icon-180.png", "/manifest.webmanifest", "/healthz", "/api/state"} {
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

func TestAlarms(t *testing.T) {
	now := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	sent := map[string]time.Time{}
	run := func(at time.Time, items ...UsageItem) string {
		st := &State{Months: map[string][]UsageItem{"2026-01": items}}
		out, settled := Alarms(Summarize("2026-01", st, nil, 12, at), sent, 1, at)
		var ids []string
		for _, a := range out {
			sent[a.ID] = at
			ids = append(ids, a.ID)
		}
		for _, id := range settled {
			sent[id] = at
		}
		return strings.Join(ids, " ")
	}
	u := func(day, repo string, usd float64) UsageItem { return item(day, repo, "Linux", usd, 1) }

	if got := run(now, u("2026-01-02", "a", 3)); got != "" {
		t.Fatalf("quiet month: %q", got)
	}
	// 5 USD in 10 of 31 days are too fast
	st := &State{Months: map[string][]UsageItem{"2026-01": {u("2026-01-02", "a", 5)}}}
	if s := Summarize("2026-01", st, nil, 12, now); s.RunsOut.Format(time.DateOnly) != "2026-01-25" {
		t.Fatalf("runs out %v", s.RunsOut)
	}
	if got := run(now, u("2026-01-02", "a", 5)); got != "2026-01|pace" {
		t.Fatalf("pace: %q", got)
	}
	if got := run(now.Add(time.Hour), u("2026-01-02", "a", 5)); got != "" {
		t.Fatalf("told twice: %q", got)
	}
	// Linux and macOS of a day add up to an outlier; it jumps over the 50 % level
	jump := []UsageItem{u("2026-01-02", "a", 5), u("2026-01-11", "b", .6), item("2026-01-11", "b", "macOS", 3.5, 1)}
	if got := run(now.Add(2*time.Hour), jump...); got != "2026-01|level|75 2026-01-11|outlier" {
		t.Fatalf("jump: %q", got)
	}
	if _, ok := sent["2026-01|level|50"]; !ok {
		t.Fatal("the lower level must be settled")
	}
	if got := run(now.AddDate(0, 0, 8), u("2026-01-02", "a", 9)); got != "2026-01|pace" {
		t.Fatalf("pace is repeated after a week: %q", got)
	}
	if got := run(now.AddDate(0, 0, 8), u("2026-01-02", "a", 12)); got != "2026-01|level|100" {
		t.Fatalf("limit: %q", got)
	}
}

func TestNotify(t *testing.T) {
	var got []string
	status := 500
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.FormValue("priority")+r.FormValue("message"))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	now := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	st := &State{Months: map[string][]UsageItem{"2026-01": {item("2026-01-02", "a", "Linux", 1000, .006)}}, LastPoll: now}
	a := &App{included: 12, outlier: 1, loc: time.UTC, state: st, path: filepath.Join(t.TempDir(), "state.json"),
		push: &Pushover{Endpoint: srv.URL, Token: "secret", User: "u", HTTP: srv.Client()}}
	a.tmpl = parseTemplates(a)
	ctx := context.Background()

	if err := a.notify(ctx, now); err == nil || len(st.Sent) != 0 || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a failed message must be tried again: %v %v", err, st.Sent)
	}
	status = 200
	for range 2 {
		if err := a.notify(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || !strings.Contains(got[1], "50 %") || !strings.Contains(got[1], "pace") {
		t.Fatalf("messages: %q", got)
	}
	// a restart must not repeat alarms
	if again, err := loadState(a.path); err != nil || len(again.Sent) != 2 || len(again.Alarms) != 2 {
		t.Fatalf("%+v %v", again, err)
	}
	a.lastError = "GitHub answered 401"
	for _, h := range []int{5, 7, 8} {
		a.notify(ctx, now.Add(time.Duration(h)*time.Hour))
	}
	if len(got) != 3 || !strings.Contains(got[2], "401") {
		t.Fatalf("silence: %q", got)
	}

	post := func(site string) int {
		r := httptest.NewRequest("POST", "/test", nil)
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, r)
		return w.Code
	}
	if c := post("cross-site"); c != 403 || len(got) != 3 {
		t.Fatalf("other sites must not send messages: %d", c)
	}
	if c := post("same-origin"); c != 303 || len(got) != 4 {
		t.Fatalf("test message: %d", c)
	}
}

func TestRush(t *testing.T) {
	t0 := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	st, sent := &State{}, map[string]time.Time{}
	at := func(h, used float64) *Alarm {
		now := t0.Add(time.Duration(h * float64(time.Hour)))
		st.AddSample(Sample{now, "2026-01", used})
		a := Rush(Summary{Included: 12, Used: used, LimitReached: used >= 12}, st.Samples, sent, now)
		if a != nil {
			sent[a.ID] = now
		}
		return a
	}
	if at(0, 6) != nil || at(5, 6.9) != nil {
		t.Fatal("less than a dollar is no emergency")
	}
	if a := at(6, 7.0); a != nil {
		t.Fatalf("enough left for more than a day: %v", a.Text)
	}
	if a := at(8, 8.2); a == nil || !a.Emergency || !strings.Contains(a.Text, "$1.30 in the last 6 hours, only $3.80 left") || !strings.Contains(a.Text, "18 hours") {
		t.Fatalf("no emergency: %+v", a)
	}
	if at(9, 9) != nil {
		t.Fatal("told twice")
	}
	if at(21, 9.1) != nil || at(22, 12) != nil {
		t.Fatal("slow usage or a reached limit is no emergency")
	}
	// a new month starts from zero
	st.AddSample(Sample{t0, "2026-02", 0})
	if len(st.Samples) != 1 {
		t.Fatal(st.Samples)
	}
}

func TestEmergencyPriority(t *testing.T) {
	var form map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.ParseForm(); form = r.PostForm }))
	defer srv.Close()
	now := time.Date(2026, 1, 11, 6, 0, 0, 0, time.UTC)
	st := &State{LastPoll: now, Samples: []Sample{{now.Add(-5 * time.Hour), "2026-01", 1}},
		Months: map[string][]UsageItem{"2026-01": {item("2026-01-11", "a", "Linux", 9, 1)}}}
	a := &App{included: 12, outlier: 1, loc: time.UTC, state: st, path: filepath.Join(t.TempDir(), "state.json"),
		push: &Pushover{Endpoint: srv.URL, Token: "t", User: "u", HTTP: srv.Client()}}
	if err := a.notify(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if form["priority"][0] != "2" || form["retry"] == nil || form["expire"] == nil || !strings.HasPrefix(form["message"][0], "Usage is rising very fast") {
		t.Fatalf("%v", form)
	}
}

func TestRushAtMonthEnd(t *testing.T) {
	rush := func(now time.Time, used float64) *Alarm {
		return Rush(Summary{Included: 12, Used: used}, []Sample{{now.Add(-6 * time.Hour), "2026-12", used - 1}}, nil, now)
	}
	d := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC) }
	// 1 USD in 6 hours
	if a := rush(d(29, 12), 10); a == nil || !a.Emergency { // gone on the 30th at 0:00
		t.Fatalf("two days blocked: %+v", a)
	}
	if a := rush(d(31, 6), 11); a == nil || a.Emergency { // gone at 12:00
		t.Fatalf("twelve hours blocked: %+v", a)
	}
	if a := rush(d(31, 12), 9); a != nil { // would be gone in the new month
		t.Fatalf("lasts until the reset: %+v", a)
	}
}

func TestChart(t *testing.T) {
	now := time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC)
	s := Summary{Month: "2026-01", Included: 10, Used: 5, Projected: 15.5, Days: []DayRow{{Day: "2026-01-10", Used: 3}, {Day: "2026-01-02", Used: 2}}}
	c := NewChart(s, now)
	if len(c.Days) != 10 || c.Days[0].Text != "1 Jan: $0.00, total $0.00" || c.Latest != "10 Jan: $3.00, total $5.00" {
		t.Fatalf("%+v", c.Days)
	}
	if round(c.NowX) != round(1000./31) || round(c.LimitY) != round(100-100/1.15) {
		t.Fatalf("%+v", c)
	}
	// the projection ends at the upper edge instead of leaving the chart
	if !strings.HasSuffix(c.Projection, ",0.00") || strings.Contains(c.Projection, "-") {
		t.Fatal(c.Projection)
	}
	if c := NewChart(s, now.AddDate(0, 2, 0)); len(c.Days) != 31 || c.NowX != 100 {
		t.Fatalf("past month: %+v", c)
	}
	if NewChart(Summary{Month: "2026-01", Included: 10}, now) != nil {
		t.Fatal("empty month has a chart")
	}
}

// The included usage is shared, so small amounts of many repositories add up.
func TestOutlierAddsUpRepositories(t *testing.T) {
	now := time.Date(2026, 1, 11, 20, 0, 0, 0, time.UTC)
	day := "2026-01-11"
	st := &State{Months: map[string][]UsageItem{"2026-01": {
		item(day, "a", "Linux", .3, 1), item(day, "b", "Linux", .4, 1), item(day, "b", "macOS", .1, 1),
		item(day, "c", "Linux", .1, 1), item(day, "d", "Linux", .2, 1), item("2026-01-09", "a", "Linux", 2, 1)}}}
	out, _ := Alarms(Summarize("2026-01", st, nil, 12, now), nil, 1, now)
	if len(out) != 1 || !strings.HasPrefix(out[0].Text, "$1.10 used on 2026-01-11") || !strings.HasSuffix(out[0].Text, "Most of it: b $0.50, a $0.30, d $0.20. $8.90 left for 21 days, that is $0.42 a day.") {
		t.Fatalf("%+v", out)
	}
}

func TestOutlierLimit(t *testing.T) {
	limit := func(before float64, day string) float64 {
		return round(outlierLimit(Summary{Included: 12, Days: []DayRow{{Day: day, Used: 5}, {Day: "2026-01-01", Used: before}}}, day, 1))
	}
	for _, c := range []struct {
		before float64
		day    string
		want   float64
	}{
		{2, "2026-01-12", 1},       // plenty left, the fixed amount applies
		{10.5, "2026-01-22", .375}, // 1.50 for 10 days, 2.5 times 0.15
		{11, "2026-01-30", .5},     // half of the last dollar
		{11.9, "2026-01-12", .1},   // not below the minimum
		{11, "2026-01-31", 1},      // the last day may use what is left
		{12, "2026-01-12", 1},      // used up, other alarms cover that
	} {
		if got := limit(c.before, c.day); got != c.want {
			t.Errorf("%v used before %s: %v, want %v", c.before, c.day, got, c.want)
		}
	}
	if daysLeft("2028-02-28") != 2 || daysLeft("2026-12-31") != 1 {
		t.Error("days left")
	}
}

func TestDescribe(t *testing.T) {
	day := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	var list []Run
	add := func(after time.Duration, sec float64) {
		at := day
		if n := len(list); n > 0 {
			at = list[n-1].Created.Add(after)
		}
		list = append(list, Run{Created: at, Seconds: sec, Minutes: 1})
	}
	for _, g := range []int{0, 3, 10, 20, 40} {
		add(time.Duration(g)*time.Minute, 40)
	}
	add(24*time.Hour, 60) // the night is no gap
	for _, g := range []int{4, 90, 2, 14} {
		add(time.Duration(g)*time.Minute, 60)
	}
	w := describe("a", "build.yml", list, time.UTC)
	var got []int
	for _, g := range w.Gaps {
		got = append(got, g.Count)
	}
	if fmt.Sprint(got) != "[3 2 1 1 1]" || w.Close != 5 || w.MedianGap != 12*time.Minute || w.ClosePercent() != 50 {
		t.Fatalf("gaps %v, close %d, median %v", got, w.Close, w.MedianGap)
	}
	if w.Older != 40 || w.Newer != 60 || w.Trend != 1.5 || w.TrendText() != "1.5 times as long as before" || w.Median != 50 {
		t.Fatalf("%+v", w)
	}
	if w := describe("a", "b", list[:9], time.UTC); w.Trend != 0 {
		t.Fatal("trend from too few runs")
	}
}

func TestSyncRuns(t *testing.T) {
	now := time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)
	status, attempt, jobCalls := "in_progress", 1, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/closed/"):
			http.Error(w, `{"message":"Resource not accessible"}`, 403)
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			jobCalls++
			fmt.Fprint(w, `{"jobs":[
				{"conclusion":"success","runner_name":"x","started_at":"2026-01-20T10:00:00Z","completed_at":"2026-01-20T10:01:01Z"},
				{"conclusion":"failure","runner_name":"x","started_at":"2026-01-20T10:00:00Z","completed_at":"2026-01-20T10:00:20Z"},
				{"conclusion":"skipped","runner_name":"","started_at":"2026-01-20T10:00:00Z","completed_at":"2026-01-20T10:00:00Z"},
				{"conclusion":"failure","runner_name":"","started_at":"2026-01-20T10:00:00Z","completed_at":"2026-01-20T10:00:03Z"}]}`)
		default:
			fmt.Fprintf(w, `{"workflow_runs":[
				{"id":2,"path":".github/workflows/ci.yml","status":"%s","run_attempt":%d,"created_at":"2026-01-20T10:00:00Z"},
				{"id":1,"path":".github/workflows/ci.yml","status":"completed","run_attempt":1,"created_at":"2026-01-19T10:00:00Z"}]}`, status, attempt)
		}
	}))
	defer srv.Close()
	g := &GitHub{srv.URL, "me", "t", srv.Client()}
	file := filepath.Join(t.TempDir(), "runs.json")
	s, err := loadRuns(file)
	if err != nil {
		t.Fatal(err)
	}
	sync := func() {
		if err := s.Sync(context.Background(), g, []string{"closed", "open"}, now); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	if r := s.Runs["open"]; len(r) != 1 || r[0].Seconds != 81 || r[0].Minutes != 3 || r[0].Workflow != "ci.yml" {
		t.Fatalf("%+v", r)
	}
	if repos, why := s.Unreadable(); len(repos) != 1 || repos[0] != "closed" || !strings.Contains(why, "403") {
		t.Fatal(repos, why)
	}
	status = "completed"
	sync()
	sync()
	if len(s.Runs["open"]) != 2 || jobCalls != 2 {
		t.Fatalf("every run is read once: %d runs, %d calls", len(s.Runs["open"]), jobCalls)
	}
	attempt = 2
	sync()
	if len(s.Runs["open"]) != 2 || jobCalls != 3 {
		t.Fatalf("a new attempt replaces the old one: %d runs, %d calls", len(s.Runs["open"]), jobCalls)
	}
	if again, err := loadRuns(file); err != nil || len(again.Runs["open"]) != 2 {
		t.Fatal(again, err)
	}
	now = now.Add(61 * 24 * time.Hour)
	s.Sync(context.Background(), g, nil, now)
	if len(s.Runs["open"]) != 0 {
		t.Fatal("old runs stay")
	}

	a := &App{loc: time.UTC, runs: again(t, file), state: &State{}}
	a.tmpl = parseTemplates(a)
	for p, want := range map[string]int{"/runs": 200, "/runs?repo=open&workflow=ci.yml": 200, "/runs?repo=nope&workflow=x": 404} {
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != want {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func again(t *testing.T, file string) *RunStore {
	s, _ := loadRuns(file)
	s.Runs = map[string][]Run{"open": {{ID: 1, Workflow: "ci.yml", Created: time.Now(), Seconds: 81, Minutes: 3}}}
	return s
}
