package main

import (
	"fmt"
	"strings"
	"time"
)

// Chart is the running total of a month. All positions are percent of the
// plot area, measured from the top left.
type Chart struct {
	Line, Area, Even, Projection string // SVG points
	LimitY, NowX, NowY           float64
	Limit                        string
	Ticks                        []Tick
	Days                         []ChartDay
	Latest                       string
}

type Tick struct {
	X     float64
	Label string
}

// ChartDay is the column of one day, for the readout.
type ChartDay struct {
	X, W float64
	Text string
}

// NewChart draws the counted usage. It returns nil if there is nothing to draw.
func NewChart(s Summary, now time.Time) *Chart {
	first, err := time.Parse("2006-01", s.Month)
	if err != nil || len(s.Days) == 0 || now.Before(first) {
		return nil
	}
	end := first.AddDate(0, 1, 0)
	month := end.Sub(first)
	days := int(month / (24 * time.Hour))
	if now.After(end) {
		now = end
	}
	at := float64(now.Sub(first)) / float64(month)

	top := max(s.Included, s.Used) * 1.15
	x := func(share float64) float64 { return share * 100 }
	y := func(usd float64) float64 { return 100 - usd/top*100 }
	pt := func(share, usd float64) string { return fmt.Sprintf("%.2f,%.2f", x(share), y(usd)) }

	byDay := map[string]float64{}
	for _, d := range s.Days {
		byDay[d.Day] = d.Used
	}
	c := &Chart{LimitY: y(s.Included), Limit: usd(s.Included) + " included"}
	line, total := []string{pt(0, 0)}, 0.0
	for i := range days {
		day := first.AddDate(0, 0, i)
		if !day.Before(now) {
			break
		}
		used := byDay[day.Format(time.DateOnly)]
		total += used
		share := min(float64(i+1)/float64(days), at)
		line = append(line, pt(share, total))
		c.NowX, c.NowY = x(share), y(total)
		c.Latest = fmt.Sprintf("%s: %s, total %s", day.Format("2 Jan"), usd(used), usd(total))
		c.Days = append(c.Days, ChartDay{x(float64(i) / float64(days)), 100 / float64(days), c.Latest})
	}
	c.Line = strings.Join(line, " ")
	c.Area = c.Line + " " + pt(c.NowX/100, 0) + " " + pt(0, 0)
	c.Even = pt(0, 0) + " " + pt(1, s.Included)
	if s.Projected > 0 {
		// stop where the line would leave the chart
		share, usd := 1.0, s.Projected
		if usd > top {
			share = at + (1-at)*(top-total)/(usd-total)
			usd = top
		}
		c.Projection = pt(at, total) + " " + pt(share, usd)
	}
	for _, d := range []int{1, 8, 15, 22, 29} {
		if d <= days {
			c.Ticks = append(c.Ticks, Tick{x((float64(d) - .5) / float64(days)), fmt.Sprint(d)})
		}
	}
	return c
}

// sampleChart is the example on the design page.
func sampleChart() *Chart {
	now := time.Date(2026, 1, 13, 12, 0, 0, 0, time.UTC)
	return NewChart(Summary{Month: "2026-01", Included: 12, Used: 6, Projected: 14.9, Days: []DayRow{
		{Day: "2026-01-02", Used: 1}, {Day: "2026-01-06", Used: 2.5}, {Day: "2026-01-12", Used: 2.5}}}, now)
}

func sampleRuns() *RunChart {
	at := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	var list []Run
	for i := range 24 {
		list = append(list, Run{Created: at.Add(time.Duration(i) * 20 * time.Minute), Seconds: float64(50 + i%5*4 + i/12*25), Minutes: 1 + i/12})
	}
	return describe("", "", list, time.UTC).Chart(time.UTC)
}
