package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

func loadCatalogFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/catalog-response.json")
	if err != nil {
		t.Fatalf("membaca fixture katalog: %v", err)
	}
	return body
}

func TestCatalogContractFixture(t *testing.T) {
	fixture := loadCatalogFixture(t)
	if err := validateCatalogContract(fixture); err != nil {
		t.Fatalf("fixture kontrak valid ditolak: %v", err)
	}

	var parsed catalogResponse
	if err := json.Unmarshal(fixture, &parsed); err != nil {
		t.Fatalf("fixture bukan JSON valid: %v", err)
	}
	handler := NewHandler(Config{
		Logger:  discardLogger(),
		Catalog: &fakeCatalog{items: parsed.Items},
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "public, max-age=0, must-revalidate" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID kosong")
	}

	sum := sha256.Sum256(response.Body.Bytes())
	wantETag := `"` + hex.EncodeToString(sum[:]) + `"`
	if got := response.Header().Get("ETag"); got != wantETag {
		t.Fatalf("ETag = %q, want %q", got, wantETag)
	}
	if got, want := strings.TrimSpace(response.Body.String()), strings.TrimSpace(string(fixture)); got != want {
		t.Fatalf("body respons tidak sama dengan fixture kontrak\n got: %s\nwant: %s", got, want)
	}
	if err := validateCatalogContract(response.Body.Bytes()); err != nil {
		t.Fatalf("respons handler tidak valid: %v", err)
	}
}

func TestCatalogETagRevalidation(t *testing.T) {
	var parsed catalogResponse
	if err := json.Unmarshal(loadCatalogFixture(t), &parsed); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(Config{Logger: discardLogger(), Catalog: &fakeCatalog{items: parsed.Items}})

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("status pertama = %d", first.Code)
	}
	etag := first.Header().Get("ETag")

	for _, header := range []string{etag, "W/" + etag, `"other", ` + etag} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
		request.Header.Set("If-None-Match", header)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)

		if response.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match %q: status = %d, want 304", header, response.Code)
		}
		if response.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q: body harus kosong, dapat %q", header, response.Body.String())
		}
		if got := response.Header().Get("ETag"); got != etag {
			t.Fatalf("If-None-Match %q: ETag = %q, want %q", header, got, etag)
		}
		if got := response.Header().Get("Cache-Control"); got != "public, max-age=0, must-revalidate" {
			t.Fatalf("Cache-Control 304 = %q", got)
		}
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	request.Header.Set("If-None-Match", `"tidak-cocok"`)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("ETag tidak cocok: status = %d, want 200", response.Code)
	}
}

func TestCatalogUnavailable(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "tanpa store", cfg: Config{Logger: discardLogger()}},
		{name: "query gagal", cfg: Config{Logger: discardLogger(), Catalog: &fakeCatalog{err: errors.New("db down")}}},
		{name: "spec tidak valid", cfg: Config{Logger: discardLogger(), Catalog: &fakeCatalog{items: []CatalogItem{{Kind: "paper", Slug: "x", Name: "X", Spec: json.RawMessage("{")}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			NewHandler(test.cfg).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))

			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", response.Code)
			}
			if got := response.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			var payload errorEnvelope
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatalf("body galat bukan JSON: %v", err)
			}
			if payload.Error.Code != "catalog_unavailable" {
				t.Fatalf("code = %q, want catalog_unavailable", payload.Error.Code)
			}
			if payload.Error.Details == nil || len(payload.Error.Details) != 0 {
				t.Fatalf("details = %#v, want {}", payload.Error.Details)
			}
		})
	}
}

func TestCatalogEmptyItemsIsArray(t *testing.T) {
	handler := NewHandler(Config{Logger: discardLogger(), Catalog: &fakeCatalog{}})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["items"]) != "[]" {
		t.Fatalf("items = %s, want []", raw["items"])
	}
}

func TestCatalogRequestLoggingDoesNotLogBodyOrQuery(t *testing.T) {
	var buf strings.Builder
	logger := newTextLogger(&buf)
	handler := NewHandler(Config{Logger: logger, Catalog: &fakeCatalog{}})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog?token=S5_QUERY_SENTINEL", strings.NewReader("S5_BODY_SENTINEL"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	logs := buf.String()
	if strings.Contains(logs, "S5_QUERY_SENTINEL") || strings.Contains(logs, "S5_BODY_SENTINEL") {
		t.Fatalf("log memuat query/body: %s", logs)
	}
	if !strings.Contains(logs, "route=/api/v1/catalog") || !strings.Contains(logs, "request_id=") {
		t.Fatalf("log tidak memuat field allowlist: %s", logs)
	}
}

// validateCatalogContract adalah validator kontrak sisi penyedia untuk fixture uji.
func validateCatalogContract(body []byte) error {
	var payload struct {
		SchemaVersion *int `json:"schema_version"`
		Renderer      *struct {
			StripSpec           *int `json:"strip_spec"`
			LookSpec            *int `json:"look_spec"`
			FlipbookCoverSpec   *int `json:"flipbook_cover_spec"`
			VideoBackgroundSpec *int `json:"video_background_spec"`
		} `json:"renderer"`
		Items *[]struct {
			Kind      *string         `json:"kind"`
			Slug      *string         `json:"slug"`
			Name      *string         `json:"name"`
			IsNew     *bool           `json:"is_new"`
			SortOrder *int            `json:"sort_order"`
			Spec      json.RawMessage `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return fmt.Errorf("JSON tidak valid: %w", err)
	}
	if payload.SchemaVersion == nil || *payload.SchemaVersion != 1 {
		return errors.New("schema_version harus 1")
	}
	if payload.Renderer == nil || payload.Renderer.StripSpec == nil || *payload.Renderer.StripSpec != 2 ||
		payload.Renderer.LookSpec == nil || *payload.Renderer.LookSpec != 1 ||
		payload.Renderer.FlipbookCoverSpec == nil || *payload.Renderer.FlipbookCoverSpec != 1 ||
		payload.Renderer.VideoBackgroundSpec == nil || *payload.Renderer.VideoBackgroundSpec != 1 {
		return errors.New("versi renderer tidak sesuai")
	}
	if payload.Items == nil || len(*payload.Items) == 0 {
		return errors.New("items harus berisi minimal satu item")
	}

	allowedKinds := map[string]bool{"strip_design": true, "paper": true, "filter": true, "background": true, "flipbook_cover": true, "video_background": true}
	seen := map[string]bool{}
	kinds := map[string]int{}
	slugPattern := regexp.MustCompile(`^[a-z0-9-]+$`)

	for index, item := range *payload.Items {
		if item.Kind == nil || !allowedKinds[*item.Kind] {
			return fmt.Errorf("item %d kind tidak dikenal", index)
		}
		if item.Slug == nil || !slugPattern.MatchString(*item.Slug) {
			return fmt.Errorf("item %d slug tidak valid", index)
		}
		if item.Name == nil || *item.Name == "" || len([]rune(*item.Name)) > 60 {
			return fmt.Errorf("item %d name tidak valid", index)
		}
		if item.IsNew == nil || item.SortOrder == nil || *item.SortOrder < 0 {
			return fmt.Errorf("item %d metadata tidak valid", index)
		}
		key := *item.Kind + "/" + *item.Slug
		if seen[key] {
			return fmt.Errorf("item duplikat %s", key)
		}
		seen[key] = true
		kinds[*item.Kind]++

		var spec struct {
			Version int    `json:"version"`
			ID      string `json:"id"`
			Name    string `json:"name"`
			IsNew   *bool  `json:"isNew"`
		}
		if len(item.Spec) == 0 || json.Unmarshal(item.Spec, &spec) != nil {
			return fmt.Errorf("item %d spec bukan objek JSON valid", index)
		}
		wantVersion := 2
		if *item.Kind != "strip_design" {
			wantVersion = 1
		}
		if spec.Version != wantVersion {
			return fmt.Errorf("item %d versi spec %d, want %d", index, spec.Version, wantVersion)
		}
		if spec.ID != *item.Slug || spec.Name != *item.Name {
			return fmt.Errorf("item %d spec.id/name tidak konsisten", index)
		}
		if *item.Kind == "strip_design" && ((spec.IsNew != nil && *spec.IsNew) != *item.IsNew) {
			return fmt.Errorf("item %d is_new tidak konsisten dengan spec.isNew", index)
		}
	}
	for kind := range allowedKinds {
		if kinds[kind] == 0 {
			return fmt.Errorf("kelompok %s kosong", kind)
		}
	}
	return nil
}

func TestCatalogContractMutationsRejected(t *testing.T) {
	base := loadCatalogFixture(t)

	mutate := func(change func(map[string]any)) []byte {
		var doc map[string]any
		if err := json.Unmarshal(base, &doc); err != nil {
			t.Fatal(err)
		}
		change(doc)
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}

	mutations := map[string][]byte{
		"schema_version salah": mutate(func(doc map[string]any) { doc["schema_version"] = 2 }),
		"renderer salah":       mutate(func(doc map[string]any) { doc["renderer"].(map[string]any)["strip_spec"] = 1 }),
		"kind tak dikenal": mutate(func(doc map[string]any) {
			items := doc["items"].([]any)
			items[0].(map[string]any)["kind"] = "template_lain"
		}),
		"slug duplikat": mutate(func(doc map[string]any) {
			items := doc["items"].([]any)
			doc["items"] = append(items, items[0])
		}),
		"name tidak konsisten": mutate(func(doc map[string]any) {
			items := doc["items"].([]any)
			items[0].(map[string]any)["name"] = "Nama Lain"
		}),
		"is_new tidak konsisten": mutate(func(doc map[string]any) {
			items := doc["items"].([]any)
			items[0].(map[string]any)["is_new"] = true
		}),
		"versi spec salah": mutate(func(doc map[string]any) {
			items := doc["items"].([]any)
			spec := items[0].(map[string]any)["spec"].(map[string]any)
			spec["version"] = 1
		}),
		"items kosong": mutate(func(doc map[string]any) { doc["items"] = []any{} }),
	}
	for name, body := range mutations {
		if err := validateCatalogContract(body); err == nil {
			t.Errorf("mutasi %q tidak terdeteksi", name)
		}
	}
}
