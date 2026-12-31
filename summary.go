package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

type RepoRow struct {
	Name                string
	Minutes, Used, Free float64
	Public              bool
	Share               float64 // percent of the largest row, for the bar
}

type DayRow struct {
	Day   string
	Used  float64
	Share float64
}

// RepoDay is what one repository used on one day.
type RepoDay struct {
	Day, Repo string
	Used      float64
}

// Summary is what one month looks like. Amounts are gross US dollars.
type Summary struct {
	Month                string
	Included             float64
	Used, Free           float64 // what counts against the included usage, and what does not
	Percent, BarPercent  float64
	LimitReached         bool
	Minutes, FreeMinutes float64
	Projected            float64   // at the end of the month, 0 if unknown
	RunsOut              time.Time // when the included usage ends at this pace
	Repos                []RepoRow
	Days                 []DayRow
	RepoDays             []RepoDay
}

// parseCounted reads corrections like "2026-12/my-repo=3.38". They count usage
// of repositories that became public before the app could notice it.
func parseCounted(s string) (map[string]float64, error) {
	out := map[string]float64{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		key, val, _ := strings.Cut(part, "=")
		month, repo, _ := strings.Cut(key, "/")
		_, monthErr := time.Parse("2006-01", month)
		usd, err := strconv.ParseFloat(val, 64)
		if monthErr != nil || repo == "" || err != nil || !(usd >= 0) {
			return nil, fmt.Errorf("COUNTED_USD: %q does not look like 2026-12/my-repo=3.38", part)
		}
		out[key] = usd
	}
	return out, nil
}

// Summarize adds up the Actions minutes of a month.
func Summarize(month string, st *State, counted map[string]float64, included float64, now time.Time) Summary {
	s := Summary{Month: month, Included: included}

	type usage struct{ minutes, gross float64 }
	byKey := map[usageKey]usage{}
	var order []usageKey
	for _, u := range st.Months[month] {
		if !u.IsActionsMinutes() {
			continue
		}
		k := usageKey{u.Day(), u.Repo(), u.SKU}
		v, ok := byKey[k]
		if !ok {
			order = append(order, k)
		}
		byKey[k] = usage{v.minutes + u.Quantity, v.gross + u.GrossAmount}
	}
	// by day, because a correction applies to the earliest usage
	sort.Slice(order, func(i, j int) bool { return order[i].String() < order[j].String() })

	correction := map[string]float64{}
	repos, days := map[string]*RepoRow{}, map[string]*DayRow{}
	var maxRepo, maxDay float64
	for _, k := range order {
		v := byKey[k]
		var free float64 // share of this usage
		if v.minutes > 0 {
			free = st.Free[k.String()] / v.minutes
		}
		if _, ok := correction[k.repo]; !ok {
			correction[k.repo] = counted[month+"/"+k.repo]
		}
		if move := min(correction[k.repo], v.gross*free); move > 0 {
			correction[k.repo] -= move
			free -= move / v.gross
		}

		r := repos[k.repo]
		if r == nil {
			_, public := st.PublicSince[k.repo]
			r = &RepoRow{Name: k.repo, Public: public}
			if k.repo == "" {
				r.Name = "(no repository)"
			}
			repos[k.repo] = r
		}
		d := days[k.day]
		if d == nil {
			d = &DayRow{Day: k.day}
			days[k.day] = d
		}
		used := v.gross * (1 - free)
		r.Minutes += v.minutes
		r.Used += used
		r.Free += v.gross * free
		d.Used += used
		if n := len(s.RepoDays); n > 0 && s.RepoDays[n-1].Day == k.day && s.RepoDays[n-1].Repo == r.Name {
			s.RepoDays[n-1].Used += used
		} else {
			s.RepoDays = append(s.RepoDays, RepoDay{k.day, r.Name, used})
		}
		s.Used += used
		s.Free += v.gross * free
		s.Minutes += v.minutes * (1 - free)
		s.FreeMinutes += v.minutes * free
		maxRepo, maxDay = max(maxRepo, r.Used), max(maxDay, d.Used)
	}
	s.Percent = s.Used / included * 100
	s.BarPercent = min(s.Percent, 100)
	s.LimitReached = s.Percent > 99.95 // GitHub cuts the last job at the limit

	for _, r := range repos {
		if maxRepo > 0 {
			r.Share = r.Used / maxRepo * 100
		}
		s.Repos = append(s.Repos, *r)
	}
	for _, d := range days {
		if maxDay > 0 {
			d.Share = d.Used / maxDay * 100
		}
		s.Days = append(s.Days, *d)
	}
	sort.Slice(s.Repos, func(i, j int) bool {
		a, b := s.Repos[i], s.Repos[j]
		if math.Abs(a.Used-b.Used) > 1e-9 {
			return a.Used > b.Used
		}
		if math.Abs(a.Free-b.Free) > 1e-9 {
			return a.Free > b.Free
		}
		return a.Name < b.Name
	})
	sort.Slice(s.Days, func(i, j int) bool { return s.Days[i].Day > s.Days[j].Day })

	if first, err := time.Parse("2006-01", month); err == nil && !s.LimitReached {
		end := first.AddDate(0, 1, 0)
		if elapsed := now.Sub(first); elapsed >= 24*time.Hour && now.Before(end) {
			s.Projected = s.Used * float64(end.Sub(first)) / float64(elapsed)
			if s.Used > 0 {
				s.RunsOut = first.Add(time.Duration(float64(elapsed) * included / s.Used))
			}
		}
	}
	return s
}

func sortDesc(s []string) { sort.Sort(sort.Reverse(sort.StringSlice(s))) }
