package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// resetProjectsCache clears global cache state between tests.
func resetProjectsCache() {
	projectsCacheMu.Lock()
	projectsCache = map[string]projectsCacheEntry{}
	projectsCacheMu.Unlock()
	nowFunc = time.Now
}

// A user must never read another user's cached projects.
func TestProjectsCacheIsolation(t *testing.T) {
	resetProjectsCache()
	defer resetProjectsCache()

	projectsCachePut("token-user-A", []grillProject{{Name: "A-only", ProjectID: "a1"}})

	if _, ok := projectsCacheGet("token-user-B"); ok {
		t.Fatal("user B read a cache entry keyed by user A's token — cross-tenant leak")
	}
	got, ok := projectsCacheGet("token-user-A")
	if !ok || len(got) != 1 || got[0].Name != "A-only" {
		t.Fatalf("user A should read own entry, got ok=%v val=%v", ok, got)
	}
}

// The raw token must not be retained as a map key.
func TestProjectsCacheKeyHashed(t *testing.T) {
	resetProjectsCache()
	defer resetProjectsCache()

	token := "poma_acc_supersecret_value"
	projectsCachePut(token, []grillProject{{Name: "x"}})

	projectsCacheMu.Lock()
	defer projectsCacheMu.Unlock()
	for k := range projectsCache {
		if strings.Contains(k, "supersecret") || k == token {
			t.Fatalf("cache key retains raw token: %q", k)
		}
	}
}

// Empty tokens are never cached (would otherwise be a shared bucket).
func TestProjectsCacheEmptyTokenNotCached(t *testing.T) {
	resetProjectsCache()
	defer resetProjectsCache()

	projectsCachePut("", []grillProject{{Name: "x"}})
	if _, ok := projectsCacheGet(""); ok {
		t.Fatal("empty token should never be cached")
	}
}

// Entries expire and are evicted after the TTL.
func TestProjectsCacheExpiry(t *testing.T) {
	resetProjectsCache()
	defer resetProjectsCache()

	base := time.Unix(1_000_000, 0)
	nowFunc = func() time.Time { return base }
	projectsCachePut("tok", []grillProject{{Name: "x"}})

	if _, ok := projectsCacheGet("tok"); !ok {
		t.Fatal("entry should be live immediately after put")
	}

	// Advance past the TTL: get must miss, and a subsequent put must have
	// evicted the stale entry.
	nowFunc = func() time.Time { return base.Add(projectsCacheTTL + time.Second) }
	if _, ok := projectsCacheGet("tok"); ok {
		t.Fatal("entry should be expired after TTL")
	}
	projectsCachePut("other", []grillProject{{Name: "y"}})

	projectsCacheMu.Lock()
	_, staleStillThere := projectsCache[projectsCacheKey("tok")]
	projectsCacheMu.Unlock()
	if staleStillThere {
		t.Fatal("expired entry should have been evicted on put")
	}
}

// exampleProjectsFixture covers GET /projects fields the scope resolver depends
// on: id/project_id, account_id, orga_id, product, and is_default.
var exampleProjectsFixture = []grillProject{
	{ID: "c1c1c1c1", ProjectID: "c1c1c1c1", AccountID: "a1a1a1a1", Name: "Default Project", Product: "primecut", IsDefault: true},
	{ID: "c2c2c2c2", ProjectID: "c2c2c2c2", AccountID: "a1a1a1a1", Name: "Default Workspace", Product: "grill", IsDefault: true},
	{ID: "c3c3c3c3", ProjectID: "c3c3c3c3", AccountID: "a2a2a2a2", OrgaID: "b1b1b1b1", Name: "example-search", Product: "grill", IsDefault: false},
	{ID: "c4c4c4c4", ProjectID: "c4c4c4c4", AccountID: "a1a1a1a1", Name: "demo-protected", Product: "primecut", Protected: true, IsDefault: false},
	{ID: "c5c5c5c5", ProjectID: "c5c5c5c5", AccountID: "a1a1a1a1", OrgaID: "b1b1b1b1", Name: "demo-docs", Product: "grill", IsDefault: false},
}

func TestScopeFromProjects(t *testing.T) {
	tests := []struct {
		name          string
		projectID     string
		namespace     string
		source        string
		wantName      string
		wantIsDefault bool
		wantNamespace string
	}{
		{
			// index4ai_docs_list default case: authoritative account_ namespace.
			name:          "docs list account default namespace",
			namespace:     "account_a1a1a1a1",
			source:        "account default (no project_id set)",
			wantName:      "Default Workspace",
			wantIsDefault: true,
			wantNamespace: "account_a1a1a1a1",
		},
		{
			// index4ai_docs_list scoped to a named project: namespace is
			// "proj_<project_id>" on the wire.
			name:          "docs list named project namespace",
			namespace:     "proj_c5c5c5c5",
			source:        "project_id argument",
			wantName:      "demo-docs",
			wantIsDefault: false,
			wantNamespace: "proj_c5c5c5c5",
		},
		{
			// search/ingest with no project_id: resolve the own-account default.
			name:          "no project id resolves account default",
			source:        "account default (no project_id set)",
			wantName:      "Default Workspace",
			wantIsDefault: true,
			wantNamespace: "account_a1a1a1a1",
		},
		{
			// search/ingest scoped by explicit project_id (no namespace returned).
			name:          "explicit project id",
			projectID:     "c3c3c3c3",
			source:        "project_id argument",
			wantName:      "example-search",
			wantIsDefault: false,
			wantNamespace: "proj_c3c3c3c3",
		},
		{
			// Unknown namespace (e.g. project not visible): degrade gracefully.
			name:          "unknown namespace keeps raw value",
			namespace:     "account_ffffffff",
			source:        "account default (no project_id set)",
			wantName:      "",
			wantIsDefault: false,
			wantNamespace: "account_ffffffff",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scopeFromProjects(exampleProjectsFixture, tt.projectID, tt.namespace, tt.source)
			if got == nil {
				t.Fatal("scopeFromProjects returned nil")
			}
			if got.ProjectName != tt.wantName {
				t.Errorf("ProjectName = %q, want %q", got.ProjectName, tt.wantName)
			}
			if got.IsDefault != tt.wantIsDefault {
				t.Errorf("IsDefault = %v, want %v", got.IsDefault, tt.wantIsDefault)
			}
			if got.Namespace != tt.wantNamespace {
				t.Errorf("Namespace = %q, want %q", got.Namespace, tt.wantNamespace)
			}
			if got.Hint == "" {
				t.Error("Hint should never be empty")
			}
			if got.Source != tt.source {
				t.Errorf("Source = %q, want %q", got.Source, tt.source)
			}
		})
	}
}

// nil projects (e.g. /projects call failed) must not panic and must preserve
// the raw identifiers so the primary operation is unaffected.
func TestScopeFromProjectsNilDegrades(t *testing.T) {
	got := scopeFromProjects(nil, "", "account_a1a1a1a1", "account default (no project_id set)")
	if got == nil {
		t.Fatal("nil return")
	}
	if got.Namespace != "account_a1a1a1a1" {
		t.Errorf("Namespace = %q, want raw namespace preserved", got.Namespace)
	}
	if got.ProjectName != "" {
		t.Errorf("ProjectName = %q, want empty on nil projects", got.ProjectName)
	}
	if got.Hint == "" {
		t.Error("Hint should never be empty even without projects")
	}
}

// An orga's default grill project carries the OWNER's account_id and
// is_default=true, but its documents live in "proj_<id>", never in the owner's
// personal "account_<id>" namespace. Only is_default with no orga_id is the
// account default. The orga default is listed first on purpose: first-match
// lookups must not pick it.
var orgaDefaultFixture = []grillProject{
	{ID: "0a0a0a0a", ProjectID: "0a0a0a0a", AccountID: "a1a1a1a1", OrgaID: "b1b1b1b1", Name: "Default Index", Product: "grill", IsDefault: true},
	{ID: "c2c2c2c2", ProjectID: "c2c2c2c2", AccountID: "a1a1a1a1", Name: "Default Workspace", Product: "grill", IsDefault: true},
}

func TestScopeFromProjectsOrgaDefault(t *testing.T) {
	const acctSrc = "account default (no project_id set)"
	tests := []struct {
		name          string
		projects      []grillProject
		projectID     string
		namespace     string
		source        string
		wantName      string
		wantProjectID string
		wantIsDefault bool
		wantNamespace string
		hintHas       string
		hintNot       string
	}{
		{
			name:          "account credential without project resolves account default",
			projects:      orgaDefaultFixture,
			source:        acctSrc,
			wantName:      "Default Workspace",
			wantProjectID: "c2c2c2c2",
			wantIsDefault: true,
			wantNamespace: "account_a1a1a1a1",
			hintHas:       "default workspace",
		},
		{
			name:          "account_ namespace maps to account default, never the orga default",
			projects:      orgaDefaultFixture,
			namespace:     "account_a1a1a1a1",
			source:        acctSrc,
			wantName:      "Default Workspace",
			wantProjectID: "c2c2c2c2",
			wantIsDefault: true,
			wantNamespace: "account_a1a1a1a1",
			hintHas:       "default workspace",
		},
		{
			name:          "account_ namespace with only the orga default listed stays unresolved",
			projects:      orgaDefaultFixture[:1],
			namespace:     "account_a1a1a1a1",
			source:        acctSrc,
			wantNamespace: "account_a1a1a1a1",
			hintHas:       "default workspace",
		},
		{
			name:          "project key bound to the orga default uses proj_ namespace",
			projects:      orgaDefaultFixture[:1],
			source:        sourceProjectKey,
			wantName:      "Default Index",
			wantProjectID: "0a0a0a0a",
			wantIsDefault: false,
			wantNamespace: "proj_0a0a0a0a",
			hintHas:       "project API key",
			hintNot:       "default workspace",
		},
		{
			name:          "explicit project_id of the orga default uses proj_ namespace",
			projects:      orgaDefaultFixture,
			projectID:     "0a0a0a0a",
			source:        "project_id argument",
			wantName:      "Default Index",
			wantProjectID: "0a0a0a0a",
			wantIsDefault: false,
			wantNamespace: "proj_0a0a0a0a",
			hintHas:       `"Default Index"`,
			hintNot:       "default workspace",
		},
		{
			name:          "proj_ namespace of the orga default is not the account default",
			projects:      orgaDefaultFixture,
			namespace:     "proj_0a0a0a0a",
			source:        "project_id argument",
			wantName:      "Default Index",
			wantProjectID: "0a0a0a0a",
			wantIsDefault: false,
			wantNamespace: "proj_0a0a0a0a",
			hintNot:       "default workspace",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scopeFromProjects(tt.projects, tt.projectID, tt.namespace, tt.source)
			if got.ProjectName != tt.wantName || got.ProjectID != tt.wantProjectID || got.IsDefault != tt.wantIsDefault || got.Namespace != tt.wantNamespace {
				t.Errorf("got name=%q id=%q default=%v ns=%q; want name=%q id=%q default=%v ns=%q",
					got.ProjectName, got.ProjectID, got.IsDefault, got.Namespace, tt.wantName, tt.wantProjectID, tt.wantIsDefault, tt.wantNamespace)
			}
			if tt.hintHas != "" && !strings.Contains(got.Hint, tt.hintHas) {
				t.Errorf("hint %q lacks %q", got.Hint, tt.hintHas)
			}
			if tt.hintNot != "" && strings.Contains(got.Hint, tt.hintNot) {
				t.Errorf("hint %q must not contain %q", got.Hint, tt.hintNot)
			}
		})
	}
}

// The listing is decoded from the real wire format: orga_id must populate
// OrgaID, and grill_projects must not call the orga default the account default.
func TestGrillProjectsOrgaDefaultListing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"id":"0a0a0a0a","project_id":"0a0a0a0a","account_id":"a1a1a1a1","orga_id":"b1b1b1b1","name":"Default Index","product":"grill","protected":false,"is_default":true},
			{"id":"c2c2c2c2","project_id":"c2c2c2c2","account_id":"a1a1a1a1","name":"Default Workspace","product":"grill","protected":false,"is_default":true}
		]`))
	}))
	defer srv.Close()
	t.Setenv("POMA_API_BASE_URL", srv.URL)

	_, out, err := GrillProjects(context.Background(), nil, GrillProjectsInput{Token: "poma_acc_orgadefault"})
	if err != nil || out.Code != "" {
		t.Fatalf("err=%v out=%+v", err, out)
	}
	for _, line := range strings.Split(out.Projects, "\n") {
		switch {
		case strings.Contains(line, "Default Index"):
			if !strings.Contains(line, "default: false") || !strings.Contains(line, "org: b1b1b1b1") {
				t.Errorf("orga default line = %q", line)
			}
		case strings.Contains(line, "Default Workspace"):
			if !strings.Contains(line, "default: true") {
				t.Errorf("account default line = %q", line)
			}
		}
	}

	projects, perr := parseProjects([]byte(`[{"id":"0a0a0a0a","project_id":"0a0a0a0a","account_id":"a1a1a1a1","orga_id":"b1b1b1b1","name":"Default Index","product":"grill","is_default":true}]`))
	if perr != nil || len(projects) != 1 || projects[0].OrgaID != "b1b1b1b1" {
		t.Fatalf("orga_id not decoded: %v %+v", perr, projects)
	}
}
