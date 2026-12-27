// Package pubapi is a thin, unauthenticated client for pub.dev's public API.
// It is used to discover the real, published versions of a package (and each
// version's declared dependencies and SDK constraint) so the planner never
// has to guess what versions exist. Every proposed fix is still verified by
// the real resolver; this client only informs the search.
package pubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"time"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	"github.com/darkmintis/thaw/internal/semver"
	"github.com/darkmintis/thaw/internal/version"
)

const (
	// DefaultBaseURL is the public pub.dev API endpoint.
	DefaultBaseURL = "https://pub.dev/api"
	// maxPages bounds pagination for pathological packages.
	maxPages = 20
)

// Client fetches package metadata from pub.dev.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	// UserAgent is sent with every request.
	UserAgent string
	// Retries is the number of additional attempts after the first request
	// (plan: retry once with backoff on transient failures).
	Retries int
}

// New returns a Client with sane defaults.
func New() *Client {
	return &Client{
		BaseURL:   DefaultBaseURL,
		HTTP:      &http.Client{Timeout: 20 * time.Second},
		UserAgent: "thaw/" + version.Version,
		Retries:   1,
	}
}

// VersionPubspec is the subset of a package version's pubspec that the
// planner needs to reason about compatibility.
type VersionPubspec struct {
	Name            string         `json:"name"`
	Environment     Environment    `json:"environment"`
	Dependencies    map[string]any `json:"dependencies"`
	DevDependencies map[string]any `json:"dev_dependencies"`
}

// Environment is the pubspec environment constraint.
type Environment struct {
	SDK string `json:"sdk"`
}

// VersionEntry is one published version of a package.
type VersionEntry struct {
	Version string         `json:"version"`
	Pubspec VersionPubspec `json:"pubspec"`
}

// Package is the pub.dev package document.
type Package struct {
	Name     string         `json:"name"`
	Latest   VersionEntry   `json:"latest"`
	Versions []VersionEntry `json:"versions"`
}

// packageResponse is the wire shape of the package endpoint, including the
// pagination cursor.
type packageResponse struct {
	Name     string         `json:"name"`
	Latest   VersionEntry   `json:"latest"`
	Versions []VersionEntry `json:"versions"`
	Next     string         `json:"next"`
}

// NotFoundError indicates the package does not exist on pub.dev.
type NotFoundError struct{ Package string }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("package %q not found on pub.dev", e.Package)
}

// Get fetches all published versions of name (following pagination).
// Versions are returned in ascending order.
func (c *Client) Get(ctx context.Context, name string) (*Package, error) {
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 20 * time.Second}
	}
	if c.UserAgent == "" {
		c.UserAgent = "thaw/" + version.Version
	}
	if c.Retries == 0 {
		c.Retries = 1
	}

	var all []VersionEntry
	var latest VersionEntry
	var latestSet bool

	page := ""
	for pageNum := 0; pageNum < maxPages; pageNum++ {
		u := c.BaseURL + "/packages/" + url.PathEscape(name)
		if page != "" {
			u = c.BaseURL + page
		}
		resp, err := c.get(ctx, u)
		if err != nil {
			return nil, err
		}
		if !latestSet {
			latest = resp.Latest
			latestSet = true
		}
		all = append(all, resp.Versions...)
		if resp.Next == "" {
			break
		}
		page = resp.Next
	}

	if !latestSet && len(all) == 0 {
		return nil, &NotFoundError{Package: name}
	}
	return &Package{Name: name, Latest: latest, Versions: sortAscending(dedupe(all))}, nil
}

func sortAscending(entries []VersionEntry) []VersionEntry {
	out := append([]VersionEntry(nil), entries...)
	vs := make([]semver.Version, len(out))
	for i, e := range out {
		v, err := semver.Parse(e.Version)
		if err != nil {
			v = semver.MustParse("0.0.0")
		}
		vs[i] = v
	}
	sort.SliceStable(out, func(i, j int) bool { return vs[i].Less(vs[j]) })
	return out
}

// get performs one GET with retry/backoff, distinguishing network problems
// from "package does not exist" and from HTTP server errors.
func (c *Client) get(ctx context.Context, rawURL string) (*packageResponse, error) {
	var lastErr error
	backoff := 300 * time.Millisecond
	for attempt := 0; attempt <= c.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			backoff *= 2
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, thawerrors.Wrap(thawerrors.ClassNetwork, "building pub.dev request", err)
		}
		req.Header.Set("Accept", "application/vnd.pub.v2+json")
		req.Header.Set("User-Agent", c.UserAgent)

		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = thawerrors.WrapHint(thawerrors.ClassNetwork,
				"could not reach pub.dev", "check your internet connection and try again", err)
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = thawerrors.Wrap(thawerrors.ClassNetwork, "reading pub.dev response", readErr)
			continue
		}
		switch {
		case resp.StatusCode == http.StatusNotFound:
			var pkg packageResponse
			_ = json.Unmarshal(body, &pkg)
			return nil, &NotFoundError{Package: pkg.Name}
		case resp.StatusCode == http.StatusTooManyRequests:
			lastErr = thawerrors.New(thawerrors.ClassNetwork, "pub.dev rate limit hit")
			continue
		case resp.StatusCode >= 500:
			lastErr = thawerrors.NewHint(thawerrors.ClassNetwork,
				fmt.Sprintf("pub.dev returned HTTP %d", resp.StatusCode),
				"this is a pub.dev problem, not a dependency problem; try again shortly")
			continue
		case resp.StatusCode != http.StatusOK:
			lastErr = thawerrors.New(thawerrors.ClassNetwork,
				fmt.Sprintf("pub.dev returned HTTP %d for %s", resp.StatusCode, rawURL))
			continue
		}
		var out packageResponse
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, thawerrors.Wrap(thawerrors.ClassNetwork, "decoding pub.dev response", err)
		}
		return &out, nil
	}
	return nil, lastErr
}

func dedupe(entries []VersionEntry) []VersionEntry {
	seen := map[string]bool{}
	out := make([]VersionEntry, 0, len(entries))
	for _, e := range entries {
		if seen[e.Version] {
			continue
		}
		seen[e.Version] = true
		out = append(out, e)
	}
	return out
}

// Versions returns the sorted ascending list of version strings for a package.
func (c *Client) Versions(ctx context.Context, name string) ([]string, error) {
	pkg, err := c.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(pkg.Versions))
	for _, v := range pkg.Versions {
		out = append(out, v.Version)
	}
	return out, nil
}

// ConstraintOn returns package P's declared constraint on package dep at the
// given version (its dependencies then dev_dependencies). ok is false if P
// does not depend on dep at that version or the declaration is not a plain
// version constraint (e.g. an sdk: flutter reference).
func (e VersionEntry) ConstraintOn(dep string) (constraint string, ok bool) {
	if c, found := depsValue(e.Pubspec.Dependencies[dep]); found {
		return c, true
	}
	if c, found := depsValue(e.Pubspec.DevDependencies[dep]); found {
		return c, true
	}
	return "", false
}

// depsValue normalizes a dependency declaration to a version constraint
// string. String values pass through; mappings with a `version:` key (long-form
// hosted) are unwrapped; other shapes (sdk/git/path references) report false.
func depsValue(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		return s, true
	case map[string]any:
		if ver, ok := s["version"].(string); ok && ver != "" {
			return ver, true
		}
	}
	return "", false
}
