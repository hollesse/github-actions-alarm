package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// UsageItem is one line of GitHub's billing usage report.
type UsageItem struct {
	Date           string  `json:"date"`
	Product        string  `json:"product"`
	SKU            string  `json:"sku"`
	Quantity       float64 `json:"quantity"`
	UnitType       string  `json:"unitType"`
	PricePerUnit   float64 `json:"pricePerUnit"`
	GrossAmount    float64 `json:"grossAmount"`
	DiscountAmount float64 `json:"discountAmount"`
	NetAmount      float64 `json:"netAmount"`
	RepositoryName string  `json:"repositoryName"`
}

// Day returns the date without the time of day.
func (u UsageItem) Day() string {
	if len(u.Date) >= 10 {
		return u.Date[:10]
	}
	return u.Date
}

// Repo returns the repository name without its owner.
func (u UsageItem) Repo() string {
	return u.RepositoryName[strings.LastIndex(u.RepositoryName, "/")+1:]
}

// IsActionsMinutes tells compute time apart from storage and other products.
func (u UsageItem) IsActionsMinutes() bool {
	return strings.EqualFold(u.Product, "actions") && strings.EqualFold(u.UnitType, "minutes")
}

// GitHub is a minimal client for the two endpoints the app needs.
type GitHub struct {
	Endpoint, User, Token string
	HTTP                  *http.Client
}

func (g *GitHub) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.Endpoint+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "github-actions-alarm")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	res, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Message string }
		json.Unmarshal(body, &e)
		msg := fmt.Sprintf("GitHub answered %d: %s", res.StatusCode, e.Message)
		// GitHub names the permission a fine-grained or classic token lacks
		if p := res.Header.Get("X-Accepted-GitHub-Permissions"); p != "" {
			msg += " (needs permission: " + p + ")"
		}
		if s := res.Header.Get("X-Accepted-OAuth-Scopes"); s != "" {
			msg += " (needs scope: " + s + ")"
		}
		return fmt.Errorf("%s", msg)
	}
	return json.Unmarshal(body, out)
}

// Usage loads the report of one month.
func (g *GitHub) Usage(ctx context.Context, month time.Time) ([]UsageItem, error) {
	var out struct {
		UsageItems []UsageItem `json:"usageItems"`
	}
	path := fmt.Sprintf("/users/%s/settings/billing/usage?year=%d&month=%d", url.PathEscape(g.User), month.Year(), int(month.Month()))
	if err := g.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out.UsageItems, nil
}

// PublicRepos lists the public repositories and when they were created.
func (g *GitHub) PublicRepos(ctx context.Context) (map[string]time.Time, error) {
	public := map[string]time.Time{}
	for page := 1; ; page++ {
		var repos []struct {
			Name      string    `json:"name"`
			Private   bool      `json:"private"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err := g.get(ctx, fmt.Sprintf("/users/%s/repos?per_page=100&page=%d", url.PathEscape(g.User), page), &repos); err != nil {
			return nil, err
		}
		for _, r := range repos {
			if !r.Private {
				public[r.Name] = r.CreatedAt
			}
		}
		if len(repos) < 100 {
			return public, nil
		}
	}
}
