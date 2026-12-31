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
	Public  map[string]bool        `json:"public"`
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

func minutesByKey(items []UsageItem) map[usageKey]float64 {
	m := map[usageKey]float64{}
	for _, u := range items {
		if u.IsActionsMinutes() {
			m[usageKey{u.Day(), u.Repo(), u.SKU}] += u.Quantity
		}
	}
	return m
}

// Record stores a report and notes what changed since the previous one.
// The first report ever is the baseline and yields no changes.
func (s *State) Record(month string, items []UsageItem, now time.Time) []Change {
	var changes []Change
	if !s.LastPoll.IsZero() {
		old, cur := minutesByKey(s.Months[month]), minutesByKey(items)
		for k := range old {
			if _, ok := cur[k]; !ok {
				cur[k] = 0
			}
		}
		for k, to := range cur {
			if from := old[k]; from != to {
				changes = append(changes, Change{now, s.LastPoll, k.day, k.repo, k.sku, from, to})
			}
		}
		sort.Slice(changes, func(i, j int) bool {
			a, b := changes[i], changes[j]
			return a.Day+a.Repo+a.SKU < b.Day+b.Repo+b.SKU
		})
	}
	s.Months[month] = items
	s.Changes = append(s.Changes, changes...)
	if n := len(s.Changes) - maxChanges; n > 0 {
		s.Changes = s.Changes[n:]
	}
	return changes
}
