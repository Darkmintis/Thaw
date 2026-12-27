package pubapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const packageDoc = `{
  "name": "firebase_core",
  "latest": {
    "version": "4.1.0",
    "pubspec": {
      "name": "firebase_core",
      "environment": {"sdk": ">=3.6.0 <4.0.0"},
      "dependencies": {"firebase_core_platform_interface": "^5.0.0"}
    }
  },
  "versions": [
    {"version": "3.8.1", "pubspec": {"environment": {"sdk": ">=3.4.0 <4.0.0"}, "dependencies": {"firebase_core_platform_interface": "^4.1.0"}}},
    {"version": "4.0.0", "pubspec": {"environment": {"sdk": ">=3.5.0 <4.0.0"}, "dependencies": {"firebase_core_platform_interface": "^5.0.0"}}},
    {"version": "4.1.0", "pubspec": {"environment": {"sdk": ">=3.6.0 <4.0.0"}, "dependencies": {"firebase_core_platform_interface": "^5.0.0"}}}
  ]
}`

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &Client{
		BaseURL:   srv.URL,
		HTTP:      srv.Client(),
		UserAgent: "thaw/test",
		Retries:   1,
	}
}

func TestGet(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/packages/firebase_core" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("User-Agent") == "" {
			t.Error("expected User-Agent header")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(packageDoc))
	})
	pkg, err := c.Get(context.Background(), "firebase_core")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if pkg.Latest.Version != "4.1.0" {
		t.Errorf("latest = %q", pkg.Latest.Version)
	}
	if len(pkg.Versions) != 3 {
		t.Errorf("versions = %d, want 3", len(pkg.Versions))
	}
	// Constraint lookup across deps/dev_deps.
	if con, ok := pkg.Versions[2].ConstraintOn("firebase_core_platform_interface"); !ok || con != "^5.0.0" {
		t.Errorf("ConstraintOn = %q, %v", con, ok)
	}
	if _, ok := pkg.Versions[2].ConstraintOn("nonexistent"); ok {
		t.Error("expected ok=false for missing dep")
	}
}

func TestGetNotFound(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error": {"message": "Package not found"}}`))
	})
	_, err := c.Get(context.Background(), "not_a_real_package")
	if err == nil {
		t.Fatal("expected NotFound error")
	}
	var nf *NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("expected NotFoundError, got %T: %v", err, err)
	}
}

func TestGetRetriesOnServerError(t *testing.T) {
	var calls int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(packageDoc))
	})
	pkg, err := c.Get(context.Background(), "firebase_core")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2 (one retry)", calls)
	}
	if len(pkg.Versions) != 3 {
		t.Errorf("versions = %d", len(pkg.Versions))
	}
}

func TestGetNetworkError(t *testing.T) {
	c := &Client{BaseURL: "http://127.0.0.1:1", HTTP: &http.Client{}, UserAgent: "thaw/test", Retries: 1}
	_, err := c.Get(context.Background(), "firebase_core")
	if err == nil {
		t.Fatal("expected network error")
	}
	if !strings.Contains(err.Error(), "reach pub.dev") {
		t.Errorf("expected network hint, got %v", err)
	}
}

func TestGetTimeout(t *testing.T) {
	// A server that responds far slower than the client timeout forces the
	// client-side timeout to fire, which must surface as a distinct network
	// problem, not a bogus result.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second) // always later than the client timeout
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections() // unblock Close instead of waiting for the hanging handler
		srv.Close()
	})
	c := &Client{
		BaseURL:   srv.URL,
		HTTP:      &http.Client{Timeout: 50 * time.Millisecond},
		UserAgent: "thaw/test",
		Retries:   1,
	}
	_, err := c.Get(context.Background(), "firebase_core")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "reach pub.dev") {
		t.Errorf("expected network hint on timeout, got %v", err)
	}
}

func TestPagination(t *testing.T) {
	var pages int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/json")
		if pages == 1 {
			_, _ = w.Write([]byte(`{"name":"bigpkg","versions":[{"version":"1.0.0","pubspec":{}}],"next":"/packages/bigpkg?page=2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"name":"bigpkg","versions":[{"version":"2.0.0","pubspec":{}}]}`))
	})
	pkg, err := c.Get(context.Background(), "bigpkg")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if pages != 2 {
		t.Errorf("pages = %d, want 2", pages)
	}
	if len(pkg.Versions) != 2 {
		t.Errorf("versions = %d, want 2", len(pkg.Versions))
	}
}

func TestVersionsAscending(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(packageDoc))
	})
	vs, err := c.Versions(context.Background(), "firebase_core")
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	if len(vs) != 3 {
		t.Fatalf("versions = %v", vs)
	}
	if vs[0] != "3.8.1" || vs[2] != "4.1.0" {
		t.Errorf("order = %v", vs)
	}
}

func TestVersionEntryJSONShape(t *testing.T) {
	// Validate that dependencies can be absent (pubspec may omit them).
	var e VersionEntry
	if err := json.Unmarshal([]byte(`{"version":"1.0.0","pubspec":{"name":"x"}}`), &e); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.ConstraintOn("anything"); ok {
		t.Error("expected no dep")
	}
}

func TestMapValuedDependency(t *testing.T) {
	// Map-valued deps (sdk/path/git hosted) must decode. The pub.dev versions
	// list uses both plain strings and objects like {"version": "..."}.
	var e VersionEntry
	if err := json.Unmarshal([]byte(`{
		"version": "3.8.1",
		"pubspec": {
			"name": "firebase_core",
			"dependencies": {
				"flutter": {"sdk": "flutter"},
				"firebase_core_platform_interface": {"version": "^5.0.0"},
				"plain": "^1.2.3"
			}
		}
	}`), &e); err != nil {
		t.Fatal(err)
	}
	if con, ok := e.ConstraintOn("firebase_core_platform_interface"); !ok || con != "^5.0.0" {
		t.Errorf("map_versioned dep = %q, %v", con, ok)
	}
	if con, ok := e.ConstraintOn("plain"); !ok || con != "^1.2.3" {
		t.Errorf("plain dep = %q, %v", con, ok)
	}
	if _, ok := e.ConstraintOn("flutter"); ok {
		t.Error("sdk dep (flutter) should not be surfaced as a version constraint")
	}
}
