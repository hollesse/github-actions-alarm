package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	runsKeep     = 60 * 24 * time.Hour
	runsInterval = 15 * time.Minute
	// runsPerSync spreads the first import over several syncs, because every
	// run needs a request of its own.
	runsPerSync = 400
	// trendMinRuns is how many runs it takes to compare two halves.
	trendMinRuns = 10
)

// Run is one finished workflow run.
type Run struct {
	ID       int64     `json:"id"`
	Attempt  int       `json:"attempt"`
	Workflow string    `json:"workflow"`
	Created  time.Time `json:"created"`
	Seconds  float64   `json:"seconds"` // all jobs together
	Minutes  int       `json:"minutes"` // every job rounded up, like GitHub bills it
}

// RunStore keeps the runs of the last weeks. It has its own file, because it
// is much bigger than the state and changes less often.
type RunStore struct {
	mu     sync.Mutex
	path   string
	Runs   map[string][]Run     `json:"runs"`   // by repository, oldest first
	Synced map[string]time.Time `json:"synced"` // everything before is stored
	errs   map[string]string
}

func loadRuns(path string) (*RunStore, error) {
	s := &RunStore{path: path}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, s)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if s.Runs == nil {
		s.Runs = map[string][]Run{}
	}
	if s.Synced == nil {
		s.Synced = map[string]time.Time{}
	}
	s.errs = map[string]string{}
	return s, err
}

type apiRun struct {
	ID         int64     `json:"id"`
	Path       string    `json:"path"`
	Status     string    `json:"status"`
	RunAttempt int       `json:"run_attempt"`
	CreatedAt  time.Time `json:"created_at"`
}

// RunsSince lists the runs of a repository, newest first.
func (g *GitHub) RunsSince(ctx context.Context, repo string, since time.Time) ([]apiRun, error) {
	var all []apiRun
	for page := 1; ; page++ {
		var out struct {
			WorkflowRuns []apiRun `json:"workflow_runs"`
		}
		q := url.Values{"created": {">=" + since.UTC().Format(time.RFC3339)}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := g.get(ctx, fmt.Sprintf("/repos/%s/%s/actions/runs?%s", url.PathEscape(g.User), url.PathEscape(repo), q.Encode()), &out); err != nil {
			return nil, err
		}
		all = append(all, out.WorkflowRuns...)
		if len(out.WorkflowRuns) < 100 {
			return all, nil
		}
	}
}

// RunTime adds up the jobs of a run, including earlier attempts.
func (g *GitHub) RunTime(ctx context.Context, repo string, id int64) (seconds float64, minutes int, err error) {
	for page := 1; ; page++ {
		var out struct {
			Jobs []struct {
				Conclusion  string     `json:"conclusion"`
				RunnerName  string     `json:"runner_name"`
				StartedAt   *time.Time `json:"started_at"`
				CompletedAt *time.Time `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := g.get(ctx, fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=all&per_page=100&page=%d", url.PathEscape(g.User), url.PathEscape(repo), id, page), &out); err != nil {
			return 0, 0, err
		}
		for _, j := range out.Jobs {
			if j.Conclusion == "skipped" || j.RunnerName == "" || j.StartedAt == nil || j.CompletedAt == nil {
				continue // never ran
			}
			s := max(0, j.CompletedAt.Sub(*j.StartedAt).Seconds())
			seconds += s
			minutes += max(1, int(math.Ceil(s/60)))
		}
		if len(out.Jobs) < 100 {
			return seconds, minutes, nil
		}
	}
}

// Sync stores new finished runs of the given repositories. One repository
// that cannot be read does not stop the others.
func (s *RunStore) Sync(ctx context.Context, g *GitHub, repos []string, now time.Time) error {
	budget := runsPerSync
	for _, repo := range repos {
		if ctx.Err() != nil || budget <= 0 {
			break
		}
		n, err := s.syncRepo(ctx, g, repo, now, budget)
		budget -= n
		s.mu.Lock()
		delete(s.errs, repo)
		if err != nil {
			s.errs[repo] = err.Error()
			slog.Warn("runs not read", "repo", repo, "err", err)
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for repo, runs := range s.Runs {
		i := 0
		for i < len(runs) && now.Sub(runs[i].Created) > runsKeep {
			i++
		}
		s.Runs[repo] = runs[i:]
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(s.path+".tmp", s.path)
}

func (s *RunStore) syncRepo(ctx context.Context, g *GitHub, repo string, now time.Time, budget int) (fetched int, err error) {
	s.mu.Lock()
	since := now.Add(-runsKeep)
	if t, ok := s.Synced[repo]; ok {
		since = t.Add(-24 * time.Hour) // runs that were still going, or were started again
	}
	known := map[int64]int{}
	for _, r := range s.Runs[repo] {
		known[r.ID] = r.Attempt
	}
	s.mu.Unlock()

	list, err := g.RunsSince(ctx, repo, since)
	if err != nil {
		return 0, err
	}
	var fresh []Run
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		replaced := map[int64]bool{}
		for _, r := range fresh {
			replaced[r.ID] = true
		}
		runs := fresh
		for _, r := range s.Runs[repo] {
			if !replaced[r.ID] {
				runs = append(runs, r)
			}
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i].Created.Before(runs[j].Created) })
		s.Runs[repo] = runs
	}()
	for i := len(list) - 1; i >= 0; i-- {
		r := list[i]
		if r.Status != "completed" || known[r.ID] == r.RunAttempt {
			continue
		}
		if fetched == budget {
			return fetched, nil // the rest comes with the next sync
		}
		sec, min, err := g.RunTime(ctx, repo, r.ID)
		if err != nil {
			return fetched, err
		}
		fetched++
		fresh = append(fresh, Run{r.ID, r.RunAttempt, path.Base(r.Path), r.CreatedAt, sec, min})
	}
	s.mu.Lock()
	s.Synced[repo] = now
	s.mu.Unlock()
	return fetched, nil
}

// GapBucket counts how often a run followed the previous one of the same day.
type GapBucket struct {
	Label string
	Count int
	Share float64
}

// Workflow describes the runs of one workflow in the last weeks.
type Workflow struct {
	Repo, Name string
	Runs       int
	Minutes    int
	PerRun     float64 // billed minutes
	Median     float64 // seconds
	Longest    float64
	// Close counts runs that started within 15 minutes of the previous one.
	Close     int
	MedianGap time.Duration // between runs of the same day, 0 without any
	Gaps      []GapBucket
	// Older and Newer are the median seconds of the two halves of all runs.
	Older, Newer, Trend float64
	list                []Run
}

// ClosePercent is the share of runs that came within 15 minutes.
func (w Workflow) ClosePercent() float64 { return float64(w.Close) / float64(w.Runs) * 100 }

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	v = append([]float64(nil), v...)
	sort.Float64s(v)
	if n := len(v); n%2 == 0 {
		return (v[n/2-1] + v[n/2]) / 2
	}
	return v[len(v)/2]
}

// Workflows sums up the stored runs, most expensive first.
func (s *RunStore) Workflows(loc *time.Location) []Workflow {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Workflow
	for repo, runs := range s.Runs {
		by := map[string][]Run{}
		for _, r := range runs {
			if r.Minutes > 0 { // skipped runs cost nothing
				by[r.Workflow] = append(by[r.Workflow], r)
			}
		}
		for name, list := range by {
			out = append(out, describe(repo, name, list, loc))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Minutes != out[j].Minutes {
			return out[i].Minutes > out[j].Minutes
		}
		return out[i].Repo+out[i].Name < out[j].Repo+out[j].Name
	})
	return out
}

func describe(repo, name string, list []Run, loc *time.Location) Workflow {
	w := Workflow{Repo: repo, Name: name, Runs: len(list), list: list}
	limits := []struct {
		label string
		below time.Duration
	}{{"under 5 min", 5 * time.Minute}, {"5 to 15 min", 15 * time.Minute}, {"15 to 30 min", 30 * time.Minute}, {"30 to 60 min", time.Hour}, {"over 1 h", math.MaxInt64}}
	for _, l := range limits {
		w.Gaps = append(w.Gaps, GapBucket{Label: l.label})
	}
	var seconds, gaps []float64
	day := func(t time.Time) string { return t.In(loc).Format(time.DateOnly) }
	for i, r := range list {
		w.Minutes += r.Minutes
		seconds = append(seconds, r.Seconds)
		w.Longest = max(w.Longest, r.Seconds)
		// nights and breaks between days say nothing about how dense the runs are
		if i == 0 || day(r.Created) != day(list[i-1].Created) {
			continue
		}
		gap := r.Created.Sub(list[i-1].Created)
		gaps = append(gaps, gap.Seconds())
		if gap < 15*time.Minute {
			w.Close++
		}
		for b, l := range limits {
			if gap < l.below {
				w.Gaps[b].Count++
				break
			}
		}
	}
	for i := range w.Gaps {
		if len(gaps) > 0 {
			w.Gaps[i].Share = float64(w.Gaps[i].Count) / float64(len(gaps)) * 100
		}
	}
	w.PerRun = float64(w.Minutes) / float64(w.Runs)
	w.Median = median(seconds)
	w.MedianGap = time.Duration(median(gaps) * float64(time.Second))
	if n := len(seconds); n >= trendMinRuns {
		w.Older, w.Newer = median(seconds[:n/2]), median(seconds[n/2:])
		if w.Older > 0 {
			w.Trend = w.Newer / w.Older
		}
	}
	return w
}

// TrendText says how the duration develops.
func (w Workflow) TrendText() string {
	switch {
	case w.Trend == 0:
		return "too few runs for a trend"
	case w.Trend >= 1.1:
		return fmt.Sprintf("%.1f times as long as before", w.Trend)
	case w.Trend <= .9:
		return fmt.Sprintf("%.0f %% shorter than before", (1-w.Trend)*100)
	}
	return "as long as before"
}

// RunChart shows the duration of every run in order.
type RunChart struct {
	Dots                   []RunDot
	OlderY, NewerY, SplitX float64
	Trend                  bool
	Top, Latest            string
}

type RunDot struct {
	X, W, CX, Y float64
	Text        string
}

func (w Workflow) Chart(loc *time.Location) *RunChart {
	top := w.Longest * 1.1
	if top == 0 {
		return nil
	}
	n := float64(len(w.list))
	c := &RunChart{Trend: w.Trend > 0, Top: seconds(w.Longest)}
	y := func(s float64) float64 { return 100 - s/top*100 }
	for i, r := range w.list {
		x := float64(i) / n * 100
		c.Latest = fmt.Sprintf("%s: %s, %d min billed", r.Created.In(loc).Format("2 Jan 15:04"), seconds(r.Seconds), r.Minutes)
		c.Dots = append(c.Dots, RunDot{x, 100 / n, x + 50/n, y(r.Seconds), c.Latest})
	}
	c.OlderY, c.NewerY, c.SplitX = y(w.Older), y(w.Newer), float64(len(w.list)/2)/n*100
	return c
}

func seconds(s float64) string {
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d:%02d min", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d h %02d min", int(d.Hours()), int(d.Minutes())%60)
}

// Unreadable lists the repositories whose runs could not be read.
func (s *RunStore) Unreadable() (repos []string, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.errs {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	if len(repos) > 0 {
		reason = s.errs[repos[0]]
	}
	return repos, reason
}

// billedRepos names the repositories that used minutes, private ones first.
func (a *App) billedRepos() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, items := range a.state.Months {
		for _, u := range items {
			if r := u.Repo(); r != "" && u.IsActionsMinutes() && !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		_, a1 := a.state.PublicSince[out[i]]
		_, b1 := a.state.PublicSince[out[j]]
		if a1 != b1 {
			return b1
		}
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}

func (a *App) runsLoop(ctx context.Context) {
	for {
		wait := runsInterval
		if repos := a.billedRepos(); len(repos) == 0 {
			wait = 10 * time.Second // the first billing report is not there yet
		} else if err := a.runs.Sync(ctx, a.github, repos, time.Now().UTC()); err != nil {
			slog.Error("runs not saved", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
