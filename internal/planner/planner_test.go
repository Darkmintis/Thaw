package planner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	thawerrors "github.com/darkmintis/thaw/internal/errors"
	"github.com/darkmintis/thaw/internal/explainer"
	"github.com/darkmintis/thaw/internal/project"
	"github.com/darkmintis/thaw/internal/pubapi"
	"github.com/darkmintis/thaw/internal/verifier"
	"gopkg.in/yaml.v3"
)

type exitErr struct{}

func (*exitErr) Error() string { return "exit status 1" }

// resolverFake mimics a real pub resolver: it reads the scratch pubspec and
// decides whether it resolves.
type resolverFake struct {
	t       *testing.T
	resolve func(pubspec string) (bool, string)
}

func (f *resolverFake) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml"))
	if err != nil {
		f.t.Fatalf("resolver: reading scratch pubspec: %v", err)
		return "", err
	}
	ok, stderr := f.resolve(string(data))
	if ok {
		return "Resolving dependencies... Got dependencies!", nil
	}
	return "", thawerrors.WrapStderr(thawerrors.ClassExec, "pub get failed", stderr, &exitErr{})
}

// parseDeps returns the plain dependencies and sdk constraint of a pubspec.
func parsePubspec(t *testing.T, pubspec string) (deps map[string]string, sdk string) {
	t.Helper()
	var raw struct {
		Dependencies map[string]string `yaml:"dependencies"`
		Environment  struct {
			SDK string `yaml:"sdk"`
		} `yaml:"environment"`
	}
	if err := yaml.Unmarshal([]byte(pubspec), &raw); err != nil {
		t.Fatalf("parse pubspec: %v\n%s", err, pubspec)
	}
	return raw.Dependencies, raw.Environment.SDK
}

func newAPI(t *testing.T, handler http.HandlerFunc) *pubapi.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &pubapi.Client{BaseURL: srv.URL, HTTP: srv.Client(), UserAgent: "thaw/test", Retries: 1}
}

func writeProject(t *testing.T, name string, pubspec string) *project.Info {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "pubspec.yaml")
	if err := os.WriteFile(path, []byte(pubspec), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := project.Load(context.Background(), &resolverFake{t: t}, dir)
	if err != nil {
		t.Fatalf("project.Load: %v", err)
	}
	info.PubspecPath = path
	return info
}

const firebaseProject = `name: example
version: 1.0.0
environment:
  sdk: ">=3.4.0 <4.0.0"
dependencies:
  firebase_core: ^3.8.1
  firebase_auth: ^5.3.0
`

func firebaseAPI(t *testing.T) (*pubapi.Client, string) {
	hdl := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/packages/firebase_auth":
			_, _ = w.Write([]byte(`{"name":"firebase_auth","latest":{"version":"6.0.0","pubspec":{}},"versions":[
				{"version":"6.0.0","pubspec":{"dependencies":{"firebase_core":"^4.0.0"}}},
				{"version":"5.3.1","pubspec":{"dependencies":{"firebase_core":"<4.0.0"}}},
				{"version":"5.3.0","pubspec":{"dependencies":{"firebase_core":"<4.0.0"}}}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"package not found"}}`))
		}
	}
	return newAPI(t, hdl), ""
}

func firebaseResolver(t *testing.T, target string) *resolverFake {
	return &resolverFake{t: t, resolve: func(pubspec string) (bool, string) {
		deps, _ := parsePubspec(t, pubspec)
		core := deps["firebase_core"]
		auth := deps["firebase_auth"]
		if core != target {
			return false, "version solving failed."
		}
		switch auth {
		case "6.0.0":
			return true, ""
		case "^5.3.0":
			return false, "Because example depends on firebase_auth ^5.3.0 which depends on firebase_core <4.0.0, version solving failed."
		default:
			return false, "version solving failed."
		}
	}}
}

func TestPlanDirectOK(t *testing.T) {
	info := writeProject(t, "example", firebaseProject)
	api, _ := firebaseAPI(t)
	rr := &resolverFake{t: t, resolve: func(pubspec string) (bool, string) {
		deps, _ := parsePubspec(t, pubspec)
		if deps["firebase_core"] == "4.1.0" {
			return true, ""
		}
		return false, "version solving failed."
	}}
	res, err := Plan(context.Background(), Options{
		Package:   "firebase_core",
		Version:   "4.1.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !res.DirectOK {
		t.Fatal("expected DirectOK")
	}
	if res.Fix == nil || len(res.Fix.Changes) != 1 {
		t.Fatalf("fix = %+v", res.Fix)
	}
	if res.Fix.Changes[0].Package != "firebase_core" || res.Fix.Changes[0].To != "4.1.0" {
		t.Errorf("target change = %+v", res.Fix.Changes[0])
	}
}

func TestPlanFindsFirebaseFix(t *testing.T) {
	info := writeProject(t, "example", firebaseProject)
	api, _ := firebaseAPI(t)
	rr := firebaseResolver(t, "4.1.0")

	res, err := Plan(context.Background(), Options{
		Package:   "firebase_core",
		Version:   "4.1.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if res.DirectOK {
		t.Fatal("expected not DirectOK")
	}
	if res.Fix == nil {
		t.Fatalf("expected a fix, got %+v", res)
	}
	// Fix must include target + firebase_auth 6.0.0.
	found := map[string]string{}
	for _, c := range res.Fix.Changes {
		found[c.Package] = c.To
	}
	if found["firebase_core"] != "4.1.0" {
		t.Errorf("missing target change: %v", found)
	}
	if found["firebase_auth"] != "6.0.0" {
		t.Errorf("expected firebase_auth -> 6.0.0, got %v", found)
	}
}

func TestPlanSDKBumpFix(t *testing.T) {
	projectPubspec := `name: example
version: 1.0.0
environment:
  sdk: ">=3.4.0 <4.0.0"
dependencies:
  foo: ^1.0.0
`
	info := writeProject(t, "example", projectPubspec)
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	rr := &resolverFake{t: t, resolve: func(pubspec string) (bool, string) {
		_, sdk := parsePubspec(t, pubspec)
		if sdk == ">=3.6.0 <4.0.0" {
			return true, ""
		}
		return false, "Because example requires SDK version >=3.6.0 <4.0.0, version solving failed."
	}}

	res, err := Plan(context.Background(), Options{
		Package:   "foo",
		Version:   "2.0.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if res.Fix == nil {
		t.Fatalf("expected SDK fix, got %+v", res)
	}
	hasSDK := false
	for _, c := range res.Fix.Changes {
		if c.Target == project.TargetSDK && strings.Contains(c.To, "3.6.0") {
			hasSDK = true
		}
	}
	if !hasSDK {
		t.Errorf("expected SDK bump in fix, got %+v", res.Fix.Changes)
	}
}

func TestPlanNoFix(t *testing.T) {
	info := writeProject(t, "example", firebaseProject)
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/packages/firebase_auth":
			_, _ = w.Write([]byte(`{"name":"firebase_auth","latest":{"version":"5.5.0","pubspec":{}},"versions":[
				{"version":"5.5.0","pubspec":{"dependencies":{"firebase_core":"^4.0.0"}}},
				{"version":"5.4.0","pubspec":{"dependencies":{"firebase_core":"^4.0.0"}}}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	rr := firebaseResolver(t, "4.1.0")

	res, err := Plan(context.Background(), Options{
		Package:   "firebase_core",
		Version:   "4.1.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !res.NoFix {
		t.Fatalf("expected NoFix, got %+v", res)
	}
	if res.Closest == "" {
		t.Error("expected a closest-attempt description")
	}
	if len(res.Tried) == 0 {
		t.Error("expected tried attempts to be recorded")
	}
}

func TestPlanNetworkErrorPropagates(t *testing.T) {
	info := writeProject(t, "example", firebaseProject)
	api := &pubapi.Client{BaseURL: "http://127.0.0.1:1", HTTP: &http.Client{}, UserAgent: "thaw/test", Retries: 1}
	rr := firebaseResolver(t, "4.1.0")

	_, err := Plan(context.Background(), Options{
		Package:   "firebase_core",
		Version:   "4.1.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
	})
	if err == nil {
		t.Fatal("expected network error to propagate")
	}
}

func TestBuildDirectFixWithProvidedConflict(t *testing.T) {
	info := writeProject(t, "example", firebaseProject)
	rr := firebaseResolver(t, "4.1.0")
	// Provide a pre-parsed conflict (as the cmd layer would after running the
	// real resolver).
	conflict := explainer.Explain("Because example depends on firebase_auth ^5.3.0 which depends on firebase_core <4.0.0, version solving failed.")
	api, _ := firebaseAPI(t)
	res, err := Plan(context.Background(), Options{
		Package:   "firebase_core",
		Version:   "4.1.0",
		Project:   info,
		PubBinary: "dart",
		Verifier:  &verifier.Verifier{Runner: rr},
		API:       api,
		Conflict:  conflict,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if res.Fix == nil {
		t.Fatalf("expected fix, got %+v", res)
	}
}
