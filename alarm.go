package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	maxAlarms = 200
	// paceMinPercent keeps a single busy day early in the month from raising a pace alarm.
	paceMinPercent = 20
	paceRepeat     = 7 * 24 * time.Hour
	silentAfter    = 6 * time.Hour

	// A day is an outlier if it uses this many times its even share of what
	// was left that morning, or this part of all that was left.
	outlierShares = 2.5
	outlierPart   = .5
	outlierMinUSD = .1

	// A rush is an emergency: at the speed of the last hours, the included
	// usage would be gone within a day, with more than rushBlocked of the
	// month left. Close to the end of the month it is a normal alarm.
	rushWindow  = 6 * time.Hour
	rushRunsOut = 24 * time.Hour
	rushBlocked = 24 * time.Hour
	rushMinUSD  = 1
	rushRepeat  = 12 * time.Hour
)

var levels = []int{50, 75, 90, 100}

// Alarm is something worth telling. Its ID is sent only once.
type Alarm struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Emergency alarms repeat until they are acknowledged.
	Emergency bool `json:"emergency,omitempty"`
}

// Alarms returns what the current month gives reason to tell and has not been
// told yet. The second value holds IDs that are settled without a message.
func Alarms(s Summary, sent map[string]time.Time, outlierUSD float64, now time.Time) (out []Alarm, settled []string) {
	add := func(id, text string) {
		if _, ok := sent[id]; !ok {
			out = append(out, Alarm{ID: id, Text: text, At: now})
		}
	}

	// only the highest level that is reached, the ones below are settled with it
	top := -1
	for i, l := range levels {
		if s.Percent >= float64(l) || l == 100 && s.LimitReached {
			top = i
		}
	}
	if top >= 0 {
		id := func(i int) string { return fmt.Sprintf("%s|level|%d", s.Month, levels[i]) }
		text := fmt.Sprintf("%.0f %% of the included usage is used (%s of %s).", s.Percent, usd(s.Used), usd(s.Included))
		if s.LimitReached {
			text = "The included usage is used up. Jobs in private repositories do not start without a payment method."
		}
		add(id(top), text)
		for i := range top {
			settled = append(settled, id(i))
		}
	}

	if s.Projected > s.Included && s.Percent >= paceMinPercent {
		id := s.Month + "|pace"
		if last, ok := sent[id]; !ok || now.Sub(last) >= paceRepeat {
			out = append(out, Alarm{ID: id, At: now, Text: fmt.Sprintf("At this pace the included usage runs out on %s. So far %s of %s are used.",
				s.RunsOut.Format("2 January"), usd(s.Used), usd(s.Included))})
		}
	}

	// the report may be late, so yesterday still matters
	yesterday := now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	for _, d := range s.Days {
		if d.Day >= yesterday && d.Used >= outlierLimit(s, d.Day, outlierUSD) {
			add(d.Day+"|outlier", fmt.Sprintf("%s used on %s, that is %.0f %% of the month. Most of it: %s. %s",
				usd(d.Used), d.Day, d.Used/s.Included*100, topRepos(s.RepoDays, d.Day), leftText(s, now)))
		}
	}
	return out, settled
}

// outlierLimit is the usage from which on a day is an outlier: the fixed
// amount, or less if little is left for the rest of the month.
func outlierLimit(s Summary, day string, fixed float64) float64 {
	left := s.Included
	for _, d := range s.Days {
		if d.Day < day {
			left -= d.Used
		}
	}
	days := daysLeft(day)
	if left <= 0 || days < 2 { // used up already, or nothing left to save it for
		return fixed
	}
	return min(fixed, max(outlierMinUSD, left*min(outlierShares/float64(days), outlierPart)))
}

// daysLeft counts the days until the end of the month, including the given one.
func daysLeft(day string) int {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0
	}
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day() - t.Day() + 1
}

func leftText(s Summary, now time.Time) string {
	if s.LimitReached {
		return "Nothing is left."
	}
	left, days := s.Included-s.Used, daysLeft(now.UTC().Format(time.DateOnly))
	if days < 2 {
		return fmt.Sprintf("%s left for the last day of the month.", usd(left))
	}
	return fmt.Sprintf("%s left for %d days, that is %s a day.", usd(left), days, usd(left/float64(days)))
}

// topRepos names the three repositories that used most on a day.
func topRepos(all []RepoDay, day string) string {
	var of []RepoDay
	for _, u := range all {
		if u.Day == day && u.Used > 0 {
			of = append(of, u)
		}
	}
	sort.SliceStable(of, func(i, j int) bool { return of[i].Used > of[j].Used })
	var names []string
	for _, u := range of[:min(3, len(of))] {
		names = append(names, u.Repo+" "+usd(u.Used))
	}
	return strings.Join(names, ", ")
}

// Rush returns an alarm if the usage rises extremely fast.
func Rush(s Summary, samples []Sample, sent map[string]time.Time, now time.Time) *Alarm {
	if s.LimitReached || len(samples) == 0 {
		return nil
	}
	used, left := s.Used-samples[0].Used, s.Included-s.Used
	if used < rushMinUSD || left/used > float64(rushRunsOut)/float64(rushWindow) {
		return nil
	}
	gone := now.Add(time.Duration(left / used * float64(rushWindow)))
	blocked := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Sub(gone)
	if blocked <= 0 {
		return nil // it lasts until the included usage resets
	}
	id, emergency := "rush", blocked > rushBlocked
	if !emergency {
		id = "rush|month end"
	}
	if last, ok := sent[id]; ok && now.Sub(last) < rushRepeat {
		return nil
	}
	return &Alarm{ID: id, At: now, Emergency: emergency, Text: fmt.Sprintf(
		"Usage is rising very fast: %s in the last 6 hours, only %s left. At this speed private repositories stop building in about %.0f hours.",
		usd(used), usd(left), max(1, left/used*rushWindow.Hours()))}
}

func usd(f float64) string { return fmt.Sprintf("$%.2f", f) }

// Pushover sends messages through pushover.net.
type Pushover struct {
	Endpoint, Token, User, Link string
	HTTP                        *http.Client
}

func (p *Pushover) Enabled() bool { return p != nil && p.Token != "" && p.User != "" }

func (p *Pushover) Send(ctx context.Context, text string, emergency bool) error {
	form := url.Values{"token": {p.Token}, "user": {p.User}, "title": {"GitHub Actions"}, "message": {text}}
	if emergency {
		form.Set("priority", "2")
		form.Set("retry", "300") // seconds
		form.Set("expire", "3600")
	}
	if p.Link != "" {
		form.Set("url", p.Link)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := p.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return fmt.Errorf("Pushover answered %d: %s", res.StatusCode, b)
	}
	return nil
}

var errAlarmsOff = errors.New("alarms are off, PUSHOVER_TOKEN and PUSHOVER_USER are missing")

// notify sends everything that is new in one message. What could not be sent
// is not marked, so the next poll tries again.
func (a *App) notify(ctx context.Context, now time.Time) error {
	if !a.push.Enabled() {
		return nil
	}
	a.mu.Lock()
	var alarms []Alarm
	var settled []string
	if last := a.state.LastPoll; !last.IsZero() && now.Sub(last) > silentAfter {
		id := "silent|" + last.Format(time.RFC3339)
		if _, ok := a.state.Sent[id]; !ok {
			alarms = []Alarm{{ID: id, At: now, Text: "GitHub's report could not be read since " + last.In(a.loc).Format("2 January 15:04") + ". " + a.lastError}}
		}
	} else if a.lastError == "" {
		month := now.Format("2006-01")
		s := Summarize(month, a.state, a.counted, a.included, now)
		a.state.AddSample(Sample{now, month, s.Used})
		alarms, settled = Alarms(s, a.state.Sent, a.outlier, now)
		if r := Rush(s, a.state.Samples, a.state.Sent, now); r != nil {
			alarms = append([]Alarm{*r}, alarms...)
		}
	}
	a.mu.Unlock()
	if len(alarms) == 0 {
		return nil
	}

	var texts []string
	emergency := false
	for _, al := range alarms {
		texts = append(texts, al.Text)
		emergency = emergency || al.Emergency
	}
	if err := a.push.Send(ctx, strings.Join(texts, "\n\n"), emergency); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.Sent == nil {
		a.state.Sent = map[string]time.Time{}
	}
	for id, at := range a.state.Sent {
		if now.Sub(at) > 90*24*time.Hour {
			delete(a.state.Sent, id)
		}
	}
	for _, id := range settled {
		if _, ok := a.state.Sent[id]; !ok {
			a.state.Sent[id] = now
		}
	}
	for _, al := range alarms {
		a.state.Sent[al.ID] = now
	}
	a.state.Alarms = append(a.state.Alarms, alarms...)
	if n := len(a.state.Alarms) - maxAlarms; n > 0 {
		a.state.Alarms = a.state.Alarms[n:]
	}
	return a.state.save(a.path)
}
