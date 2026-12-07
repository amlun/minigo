package apidocs

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDocumentsAreCompleteAndMatchFeatureFlags(t *testing.T) {
	for mask := 0; mask < 16; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			features := Features{Notes: mask&1 != 0, Files: mask&2 != 0, Sessions: mask&4 != 0, Metrics: mask&8 != 0}
			var doc map[string]interface{}
			if err := json.Unmarshal(Document(features), &doc); err != nil {
				t.Fatal(err)
			}
			if doc["openapi"] != "3.0.3" {
				t.Fatal("missing OpenAPI version")
			}
			paths := doc["paths"].(map[string]interface{})
			for path, enabled := range map[string]bool{
				"/api/notes": features.Notes, "/api/notes/{id}": features.Notes,
				"/api/files": features.Files, "/api/files/{key}": features.Files,
				"/api/auth/refresh": features.Sessions, "/api/auth/logout": features.Sessions,
				"/metrics": features.Metrics, "/api/auth/me": true,
			} {
				if _, found := paths[path]; found != enabled {
					t.Fatalf("path %s: exists=%v want=%v", path, found, enabled)
				}
			}
			login := paths["/api/auth/login"].(map[string]interface{})["post"].(map[string]interface{})
			schema := login["responses"].(map[string]interface{})["200"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})["$ref"]
			want := "#/components/schemas/JWTResponse"
			if features.Sessions {
				want = "#/components/schemas/SessionResponse"
			}
			if schema != want {
				t.Fatalf("login schema=%v want=%s", schema, want)
			}
			checkReferences(t, doc, doc)
			ids := map[string]bool{}
			for path, item := range paths {
				for method, value := range item.(map[string]interface{}) {
					op := value.(map[string]interface{})
					id, ok := op["operationId"].(string)
					if !ok || id == "" || ids[id] {
						t.Fatalf("missing/duplicate operation id: %s %s", method, path)
					}
					ids[id] = true
					if len(op["responses"].(map[string]interface{})) == 0 {
						t.Fatalf("missing responses: %s %s", method, path)
					}
					if (strings.HasPrefix(path, "/api/notes") || strings.HasPrefix(path, "/api/files") || path == "/api/auth/me") && op["security"] == nil {
						t.Fatalf("missing Bearer authentication: %s %s", method, path)
					}
				}
			}
		})
	}
}

func checkReferences(t *testing.T, root map[string]interface{}, value interface{}) {
	t.Helper()
	switch v := value.(type) {
	case map[string]interface{}:
		if ref, ok := v["$ref"].(string); ok {
			var target interface{} = root
			if !strings.HasPrefix(ref, "#/") {
				t.Fatalf("unexpected external reference %s", ref)
			}
			for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				object, ok := target.(map[string]interface{})
				if !ok || object[part] == nil {
					t.Fatalf("unresolved reference %s", ref)
				}
				target = object[part]
			}
		}
		for _, child := range v {
			checkReferences(t, root, child)
		}
	case []interface{}:
		for _, child := range v {
			checkReferences(t, root, child)
		}
	}
}

func TestDocumentationEndpointsServeEmbeddedContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, Features{Notes: true})
	for _, tc := range []struct {
		path, contentType, contains string
		status                      int
	}{
		{"/docs", "text/html", "/docs/", 307},
		{"/docs/", "text/html", "/openapi.json", 200},
		{"/openapi.json", "application/json", `"/api/notes"`, 200},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Header().Get("Content-Type"), tc.contentType) || !strings.Contains(w.Body.String(), tc.contains) {
			t.Fatalf("%s: %d %v %s", tc.path, w.Code, w.Header(), w.Body.String())
		}
	}
}
