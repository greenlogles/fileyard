package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/apidocs"
)

// The spec is hand-written, so nothing stops it describing an endpoint that was
// renamed or never existed. That is the failure that matters: a client written
// against a fabricated path fails at runtime with a 404 and no clue why. These
// check the spec against the router itself.
//
// The reverse -- a route with no documentation -- is deliberately not an error.
// Coverage is a stated subset (see the spec's own description), and forcing
// every admin endpoint into the client contract would be worse than leaving
// them out.

type openAPI struct {
	OpenAPI    string                                `json:"openapi"`
	Info       map[string]any                        `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas         map[string]json.RawMessage `json:"schemas"`
		Responses       map[string]json.RawMessage `json:"responses"`
		SecuritySchemes map[string]json.RawMessage `json:"securitySchemes"`
	} `json:"components"`
}

func loadSpec(t *testing.T) *openAPI {
	t.Helper()
	var spec openAPI
	if err := json.Unmarshal(apidocs.Spec, &spec); err != nil {
		t.Fatalf("the embedded spec is not valid JSON: %v", err)
	}
	return &spec
}

var httpMethods = map[string]bool{
	"get": true, "post": true, "put": true, "patch": true,
	"delete": true, "head": true, "options": true,
}

// routerPaths reads the route table out of the source. Reading the source
// rather than the built mux because http.ServeMux does not expose its patterns,
// and a test that cannot see the real routes cannot catch a spec that drifted
// from them.
func routerPaths(t *testing.T) map[string]bool {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`HandleFunc\("([A-Z]+) ([^"]+)"`)
	out := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		out[strings.ToLower(m[1])+" "+m[2]] = true
	}
	if len(out) < 50 {
		t.Fatalf("only found %d routes in server.go; the pattern stopped matching", len(out))
	}
	return out
}

func TestSpecDocumentsOnlyRealEndpoints(t *testing.T) {
	spec := loadSpec(t)
	routes := routerPaths(t)

	for path, ops := range spec.Paths {
		for method := range ops {
			if !httpMethods[method] {
				continue
			}
			key := method + " " + path
			if !routes[key] {
				t.Errorf("the spec documents %s %s, which the router does not serve; "+
					"a client written against it would get a 404",
					strings.ToUpper(method), path)
			}
		}
	}
}

// Every $ref must resolve, or a generated client fails to build against a spec
// that looked fine.
func TestSpecReferencesResolve(t *testing.T) {
	spec := loadSpec(t)

	var doc map[string]any
	if err := json.Unmarshal(apidocs.Spec, &doc); err != nil {
		t.Fatal(err)
	}

	re := regexp.MustCompile(`"\$ref"\s*:\s*"([^"]+)"`)
	found := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(apidocs.Spec), -1) {
		found[m[1]] = true
	}
	if len(found) == 0 {
		t.Fatal("no $ref found at all; the spec lost its component references")
	}

	for ref := range found {
		if !strings.HasPrefix(ref, "#/") {
			t.Errorf("external reference %q: the spec must be self-contained", ref)
			continue
		}
		node := any(doc)
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			m, ok := node.(map[string]any)
			if !ok {
				t.Errorf("%s does not resolve", ref)
				break
			}
			next, ok := m[part]
			if !ok {
				t.Errorf("%s does not resolve: no %q", ref, part)
				break
			}
			node = next
		}
	}
	_ = spec
}

// The sync surface is the reason the spec exists. If one of these went missing
// the document would still be valid and would still describe a working server,
// while being useless for what it is for.
func TestSpecCoversTheSyncSurface(t *testing.T) {
	spec := loadSpec(t)
	required := []string{
		"get /api/spaces",
		"get /api/spaces/{id}/changes",
		"get /api/spaces/{id}/hash",
		"post /api/spaces/{id}/hashes",
		"get /api/spaces/{id}/files",
		"get /api/spaces/{id}/file",
		"put /api/spaces/{id}/file",
		"delete /api/spaces/{id}/file",
		"post /api/spaces/{id}/move",
		"post /api/spaces/{id}/uploads",
		"patch /api/uploads/{uploadId}",
		"get /api/me",
	}
	for _, want := range required {
		method, path, _ := strings.Cut(want, " ")
		if ops, ok := spec.Paths[path]; !ok {
			t.Errorf("the spec does not describe %s at all", path)
		} else if _, ok := ops[method]; !ok {
			t.Errorf("the spec describes %s but not %s on it", path, strings.ToUpper(method))
		}
	}

	// Both credentials have to be described, or a client author has no way to
	// discover that a bearer token works here.
	for _, scheme := range []string{"appToken", "sessionCookie"} {
		if _, ok := spec.Components.SecuritySchemes[scheme]; !ok {
			t.Errorf("security scheme %q is undocumented", scheme)
		}
	}
}

// --- serving --------------------------------------------------------------

func TestSpecIsServedToASignedInUser(t *testing.T) {
	f := newAPIFixture(t)

	w := f.do(t, http.MethodGet, "/api/openapi.json", f.token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json = %d, body %s", w.Code, w.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("served spec is not valid JSON: %v", err)
	}
	if doc["openapi"] == nil {
		t.Error("the served document has no openapi version")
	}
}

// The point of the gate. A homelab server ends up on the internet, and an
// unauthenticated spec enumerates every endpoint and request shape.
func TestSpecIsNeverPublic(t *testing.T) {
	f := newAPIFixture(t)

	if w := f.do(t, http.MethodGet, "/api/openapi.json", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET of the spec = %d, want 401", w.Code)
	}
}

func TestAPIDocsModes(t *testing.T) {
	for _, tt := range []struct {
		mode     string
		wantCode int
	}{
		{"auth", http.StatusOK},
		// The fixture's user is not an admin.
		{"admin", http.StatusNotFound},
		{"off", http.StatusNotFound},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			f := newAPIFixtureWith(t, func(c *fixtureConfig) { c.apiDocs = tt.mode })
			w := f.do(t, http.MethodGet, "/api/openapi.json", f.token, nil)
			if w.Code != tt.wantCode {
				t.Errorf("--api-docs=%s gave %d, want %d", tt.mode, w.Code, tt.wantCode)
			}
		})
	}
}

func TestParseMode(t *testing.T) {
	for _, in := range []string{"auth", "AUTH", " admin ", "off"} {
		if _, ok := apidocs.ParseMode(in); !ok {
			t.Errorf("ParseMode(%q) rejected a valid mode", in)
		}
	}
	for _, in := range []string{"", "public", "yes", "true"} {
		if _, ok := apidocs.ParseMode(in); ok {
			t.Errorf("ParseMode(%q) accepted an invalid mode", in)
		}
	}
}
