package main

import (
	"math"
	"sort"
	"time"
)

type RepoRow struct {
	Name                string
	Minutes, Gross, Net float64
	Public              bool
	Share               float64 // percent of the largest row, for the bar
}

type DayRow struct {
	Day           string
	Private, Free float64 // gross USD
	Share         float64
}

// Summary is what one month looks like.
type Summary struct {
	Month                string
	Included             float64
	Used, Free           float64 // gross USD that counts, and of public repositories
	Percent, BarPercent  float64
	Minutes, FreeMinutes float64
	Projected            float64 // gross USD at the end of the month, 0 if unknown
	Repos                []RepoRow
	Days                 []DayRow
}

// Summarize adds up the Actions minutes. Usage of public repositories is kept
// apart, because it is free and does not reduce the included usage.
func Summarize(month string, items []UsageItem, public map[string]bool, included float64, now time.Time) Summary {
	s := Summary{Month: month, Included: included}
	repos, days := map[string]*RepoRow{}, map[string]*DayRow{}
	for _, u := range items {
		if !u.IsActionsMinutes() {
			continue
		}
		name := u.Repo()
		if name == "" {
			name = "(no repository)"
		}
		r := repos[name]
		if r == nil {
			r = &RepoRow{Name: name, Public: public[name]}
			repos[name] = r
		}
		d := days[u.Day()]
		if d == nil {
			d = &DayRow{Day: u.Day()}
			days[u.Day()] = d
		}
		r.Minutes += u.Quantity
		r.Gross += u.GrossAmount
		r.Net += u.NetAmount
		if r.Public {
			s.Free += u.GrossAmount
			s.FreeMinutes += u.Quantity
			d.Free += u.GrossAmount
		} else {
			s.Used += u.GrossAmount
			s.Minutes += u.Quantity
			d.Private += u.GrossAmount
		}
	}
	s.Percent = s.Used / included * 100
	s.BarPercent = math.Min(s.Percent, 100)

	var maxRepo, maxDay float64
	for _, r := range repos {
		maxRepo = math.Max(maxRepo, r.Gross)
	}
	for _, d := range days {
		maxDay = math.Max(maxDay, d.Private)
	}
	for _, r := range repos {
		if maxRepo > 0 {
			r.Share = r.Gross / maxRepo * 100
		}
		s.Repos = append(s.Repos, *r)
	}
	for _, d := range days {
		if maxDay > 0 {
			d.Share = d.Private / maxDay * 100
		}
		s.Days = append(s.Days, *d)
	}
	sort.Slice(s.Repos, func(i, j int) bool {
		if s.Repos[i].Gross != s.Repos[j].Gross {
			return s.Repos[i].Gross > s.Repos[j].Gross
		}
		return s.Repos[i].Name < s.Repos[j].Name
	})
	sort.Slice(s.Days, func(i, j int) bool { return s.Days[i].Day > s.Days[j].Day })

	if first, err := time.Parse("2006-01", month); err == nil {
		end := first.AddDate(0, 1, 0)
		if elapsed := now.Sub(first); elapsed >= 24*time.Hour && now.Before(end) {
			s.Projected = s.Used * float64(end.Sub(first)) / float64(elapsed)
		}
	}
	return s
}

func sortDesc(s []string) { sort.Sort(sort.Reverse(sort.StringSlice(s))) }
