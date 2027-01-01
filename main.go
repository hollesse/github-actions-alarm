// github-actions-alarm watches how many GitHub Actions minutes an account uses.
package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"
)

//go:embed web
var webFS embed.FS

type App struct {
	github   *GitHub
	interval time.Duration
	path     string
	included float64
	counted  map[string]float64 // see parseCounted
	loc      *time.Location
	push     *Pushover
	runs     *RunStore
	outlier  float64 // US dollars of all repositories on one day
	tmpl     *template.Template

	mu        sync.Mutex
	state     *State
	lastError string
	pushError string
	lastTry   time.Time
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	interval, err := time.ParseDuration(env("POLL_INTERVAL", "5m"))
	if err != nil || interval < time.Minute {
		return fmt.Errorf("POLL_INTERVAL must be a duration of at least 1m")
	}
	var included float64
	if _, err := fmt.Sscanf(env("INCLUDED_USD", "12"), "%g", &included); err != nil || included <= 0 {
		return fmt.Errorf("INCLUDED_USD must be a positive number")
	}
	outlier, err := strconv.ParseFloat(env("OUTLIER_USD", "1"), 64)
	if err != nil || !(outlier > 0) {
		return fmt.Errorf("OUTLIER_USD must be a positive number")
	}
	counted, err := parseCounted(env("COUNTED_USD", ""))
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(env("TZ", "UTC"))
	if err != nil {
		return err
	}
	user := env("GITHUB_USER", "")
	if user == "" {
		return fmt.Errorf("GITHUB_USER is missing")
	}
	path := filepath.Join(env("DATA_DIR", "/data"), "state.json")
	state, err := loadState(path)
	if err != nil {
		return fmt.Errorf("reading state: %w", err)
	}
	app := &App{
		github: &GitHub{Endpoint: env("GITHUB_API", "https://api.github.com"), User: user, Token: env("GITHUB_BILLING_TOKEN", ""),
			HTTP: &http.Client{Timeout: 30 * time.Second}},
		interval: interval, path: path, included: included, counted: counted, loc: loc, state: state,
	}
	app.outlier = outlier
	if app.runs, err = loadRuns(filepath.Join(filepath.Dir(path), "runs.json")); err != nil {
		return fmt.Errorf("reading runs: %w", err)
	}
	app.push = &Pushover{Endpoint: env("PUSHOVER_API", "https://api.pushover.net/1/messages.json"), Token: env("PUSHOVER_TOKEN", ""),
		User: env("PUSHOVER_USER", ""), Link: env("BASE_URL", ""), HTTP: &http.Client{Timeout: 15 * time.Second}}
	app.tmpl = parseTemplates(app)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go app.loop(ctx)
	go app.runsLoop(ctx)

	srv := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	slog.Info("listening", "addr", srv.Addr, "interval", interval.String())
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (a *App) loop(ctx context.Context) {
	t := time.NewTicker(a.interval)
	defer t.Stop()
	for {
		now := time.Now().UTC()
		if err := a.poll(ctx, now); err != nil {
			slog.Error("poll failed", "err", err)
		}
		err := a.notify(ctx, now)
		if err != nil {
			slog.Error("alarm not sent", "err", err)
		}
		a.setPushError(err)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) setPushError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pushError = ""
	if err != nil {
		a.pushError = err.Error()
	}
}

// monthsToPoll adds the previous month for a few days, because late usage may still arrive.
func monthsToPoll(now time.Time) []time.Time {
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if now.Day() <= 3 {
		return []time.Time{first.AddDate(0, -1, 0), first}
	}
	return []time.Time{first}
}

func (a *App) poll(ctx context.Context, now time.Time) (err error) {
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.lastTry, a.lastError = now, ""
		if err != nil {
			a.lastError = err.Error()
		}
	}()
	reports := map[string][]UsageItem{}
	for _, m := range monthsToPoll(now) {
		items, err := a.github.Usage(ctx, m)
		if err != nil {
			return err
		}
		reports[m.Format("2006-01")] = items
	}
	public, err := a.github.PublicRepos(ctx)
	if err != nil {
		return fmt.Errorf("listing public repositories: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.StartedAt.IsZero() {
		a.state.StartedAt = now
	}
	baseline := a.state.SetPublic(public, now)
	for month, items := range reports {
		for _, c := range a.state.Record(month, items, now, baseline) {
			slog.Info("usage changed", "day", c.Day, "repo", c.Repo, "sku", c.SKU, "from", c.From, "to", c.To)
		}
	}
	a.state.LastPoll = now
	return a.state.save(a.path)
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.index)
	mux.HandleFunc("GET /design", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, "design.html", map[string]any{"Month": sampleChart(), "Runs": sampleRuns()})
	})
	for _, f := range []string{"ds.css", "chart.js", "icon.svg", "icon-180.png", "icon-192.png", "icon-512.png", "manifest.webmanifest"} {
		mux.HandleFunc("GET /"+f, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			if strings.HasSuffix(f, ".webmanifest") {
				w.Header().Set("Content-Type", "application/manifest+json")
			}
			http.ServeFileFS(w, r, webFS, "web/"+f)
		})
	}
	mux.HandleFunc("GET /runs", a.runsPage)
	mux.HandleFunc("POST /test", func(w http.ResponseWriter, r *http.Request) {
		err := errAlarmsOff
		if a.push.Enabled() {
			err = a.push.Send(r.Context(), "Test: alarms arrive on this device.", false)
		}
		a.setPushError(err)
		to := "/"
		if err == nil {
			to = "/?tested=1"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(struct {
			*State
			LastTry   time.Time `json:"lastTry"`
			LastError string    `json:"lastError"`
		}{a.state, a.lastTry, a.lastError})
	})
	return http.NewCrossOriginProtection().Handler(mux)
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	now := time.Now().UTC()
	month := now.Format("2006-01")
	if m := r.URL.Query().Get("month"); a.state.Months[m] != nil {
		month = m
	}
	view := struct {
		Summary
		Months             []string
		Chart              *Chart
		Changes            []Change
		Alarms             []Alarm
		AlarmsOn, Tested   bool
		PushError          string
		Outlier            float64
		LastPoll, Started  time.Time
		LastError, Refresh string
	}{Summary: Summarize(month, a.state, a.counted, a.included, now),
		LastPoll: a.state.LastPoll, Started: a.state.StartedAt, LastError: a.lastError, Refresh: strings.TrimSuffix(a.interval.String(), "0s"),
		AlarmsOn: a.push.Enabled(), Tested: r.URL.Query().Has("tested"), PushError: a.pushError, Outlier: a.outlier}
	view.Chart = NewChart(view.Summary, now)
	for m := range a.state.Months {
		view.Months = append(view.Months, m)
	}
	sortDesc(view.Months)
	for i := len(a.state.Changes) - 1; i >= 0 && len(view.Changes) < 50; i-- {
		view.Changes = append(view.Changes, a.state.Changes[i])
	}
	for i := len(a.state.Alarms) - 1; i >= 0 && len(view.Alarms) < 20; i-- {
		view.Alarms = append(view.Alarms, a.state.Alarms[i])
	}
	a.mu.Unlock()
	a.render(w, "index.html", view)
}

func (a *App) runsPage(w http.ResponseWriter, r *http.Request) {
	var view struct {
		All        []Workflow
		One        *Workflow
		Chart      *RunChart
		Unreadable []string
		Reason     string
	}
	view.Unreadable, view.Reason = a.runs.Unreadable()
	view.All = a.runs.Workflows(a.loc)
	if q := r.URL.Query(); q.Has("repo") {
		for _, wf := range view.All {
			if wf.Repo == q.Get("repo") && wf.Name == q.Get("workflow") {
				view.One, view.Chart = &wf, wf.Chart(a.loc)
			}
		}
		if view.One == nil {
			http.NotFound(w, r)
			return
		}
	}
	a.render(w, "runs.html", view)
}

func (a *App) render(w http.ResponseWriter, name string, data any) {
	var b bytes.Buffer
	if err := a.tmpl.ExecuteTemplate(&b, name, data); err != nil {
		slog.Error("template", "err", err)
		http.Error(w, "The page could not be rendered.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	b.WriteTo(w)
}

func parseTemplates(a *App) *template.Template {
	return template.Must(template.New("").Funcs(a.funcs()).ParseFS(webFS, "web/*.html"))
}

func (a *App) funcs() template.FuncMap {
	return template.FuncMap{
		"num":     func(f float64) string { return fmt.Sprintf("%.0f", f) },
		"usd":     usd,
		"seconds": seconds,
		"clock": func(t time.Time) string {
			if t.IsZero() {
				return "never"
			}
			return t.In(a.loc).Format("2 Jan 15:04")
		},
	}
}
