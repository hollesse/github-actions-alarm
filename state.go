package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sort"
	"time"
)

const maxChanges = 1000

// reportDelay is how long usage may take to show up in GitHub's report. For
// that long after a repository became public, new usage still counts, because
// it may come from the time when the repository was private.
const reportDelay = time.Hour

// Change records when a number in GitHub's report moved.
type Change struct {
	SeenAt time.Time `json:"seenAt"`
	// PreviousPoll is the last successful poll that still showed the old number.
	PreviousPoll time.Time `json:"previousPoll"`
	Day          string    `json:"day"`
	Repo         string    `json:"repo"`
	SKU          string    `json:"sku"`
	From         float64   `json:"from"`
	To           float64   `json:"to"`
}

// State survives restarts.
type State struct {
	StartedAt time.Time `json:"startedAt"`
	LastPoll  time.Time `json:"lastPoll"`
	// Months holds the latest report per month, keyed like 2026-12.
	Months  map[string][]UsageItem `json:"months"`
	Changes []Change               `json:"changes"`
	// PublicSince holds the public repositories. The time is zero if a
	// repository was already public when the app first looked.
	PublicSince map[string]time.Time `json:"publicSince"`
	// Free holds the minutes per usageKey that did not count.
	Free map[string]float64 `json:"free"`
	// Sent holds the alarms that were told, by ID.
	Sent   map[string]time.Time `json:"sent"`
	Alarms []Alarm              `json:"alarms"`
	// Samples holds the counted usage of the last hours, to see how fast it rises.
	Samples []Sample `json:"samples"`
}

// Sample is the counted usage of a month at one moment.
type Sample struct {
	At    time.Time `json:"at"`
	Month string    `json:"month"`
	Used  float64   `json:"used"`
}

// AddSample notes the counted usage and forgets samples outside the window.
func (s *State) AddSample(x Sample) {
	s.Samples = append(s.Samples, x)
	i := 0
	for i < len(s.Samples) && (s.Samples[i].Month != x.Month || x.At.Sub(s.Samples[i].At) > rushWindow) {
		i++
	}
	s.Samples = s.Samples[i:]
}

func loadState(path string) (*State, error) {
	s := &State{Months: map[string][]UsageItem{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Months == nil {
		s.Months = map[string][]UsageItem{}
	}
	return s, nil
}

func (s *State) save(path string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type usageKey struct{ day, repo, sku string }

func (k usageKey) String() string { return k.day + "|" + k.repo + "|" + k.sku }

func minutesByKey(items []UsageItem) map[usageKey]float64 {
	m := map[usageKey]float64{}
	for _, u := range items {
		if u.IsActionsMinutes() {
			m[usageKey{u.Day(), u.Repo(), u.SKU}] += u.Quantity
		}
	}
	return m
}

// SetPublic updates which repositories are public. The report itself does not
// say whether usage was free, and a repository can change its visibility.
// It returns true if there was nothing to compare with yet.
func (s *State) SetPublic(created map[string]time.Time, now time.Time) (first bool) {
	first = s.PublicSince == nil
	since := map[string]time.Time{}
	for repo, c := range created {
		old, known := s.PublicSince[repo]
		switch {
		case first:
			since[repo] = time.Time{}
		case known:
			since[repo] = old
		case c.After(s.LastPoll):
			since[repo] = time.Time{} // new and public from the start
		default:
			since[repo] = now
		}
	}
	s.PublicSince = since
	if first {
		s.Free = map[string]float64{}
	}
	return first
}

func (s *State) isFree(repo string, now time.Time) bool {
	since, ok := s.PublicSince[repo]
	return ok && (since.IsZero() || now.Sub(since) > reportDelay)
}

// Record stores a report and notes what changed since the previous one. With
// baseline set there is nothing to compare with, so it yields no changes.
// Call SetPublic before.
func (s *State) Record(month string, items []UsageItem, now time.Time, baseline bool) []Change {
	var changes []Change
	old, cur := minutesByKey(s.Months[month]), minutesByKey(items)
	for k := range old {
		if _, ok := cur[k]; !ok {
			cur[k] = 0
		}
	}
	for k, to := range cur {
		from := old[k]
		if baseline {
			from = 0
		}
		id := k.String()
		if to > from && s.isFree(k.repo, now) {
			s.Free[id] += to - from
		}
		if f := min(s.Free[id], to); f > 0 {
			s.Free[id] = f
		} else {
			delete(s.Free, id)
		}
		if from != to && !baseline {
			changes = append(changes, Change{now, s.LastPoll, k.day, k.repo, k.sku, from, to})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		return a.Day+a.Repo+a.SKU < b.Day+b.Repo+b.SKU
	})
	s.Months[month] = items
	s.Changes = append(s.Changes, changes...)
	if n := len(s.Changes) - maxChanges; n > 0 {
		s.Changes = s.Changes[n:]
	}
	return changes
}
