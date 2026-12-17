package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func openIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL tidak diatur; uji integrasi PostgreSQL dilewati")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("membuka pool: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestPostgresCatalogIntegration(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()
	store := NewPostgresStore(pool)

	fixtureSlugs := []struct {
		kind   string
		slug   string
		status string
	}{
		{"strip_design", "s5-fixture-draft-design", "draft"},
		{"strip_design", "s5-fixture-archived-design", "archived"},
		{"paper", "s5-fixture-draft-paper", "draft"},
		{"paper", "s5-fixture-archived-paper", "archived"},
		{"filter", "s5-fixture-draft-filter", "draft"},
		{"filter", "s5-fixture-archived-filter", "archived"},
		{"background", "s5-fixture-draft-background", "draft"},
		{"background", "s5-fixture-archived-background", "archived"},
		{"flipbook_cover", "s7-fixture-draft-cover", "draft"},
		{"flipbook_cover", "s7-fixture-archived-cover", "archived"},
		{"video_background", "s7-fixture-draft-video-background", "draft"},
		{"video_background", "s7-fixture-archived-video-background", "archived"},
	}
	for _, fixture := range fixtureSlugs {
		if _, err := pool.Exec(ctx, `DELETE FROM catalog_items WHERE kind = $1 AND slug = $2`, fixture.kind, fixture.slug); err != nil {
			t.Fatalf("membersihkan fixture lama: %v", err)
		}
		spec := `{"version":1,"id":"` + fixture.slug + `","name":"Fixture Uji","color":"#FFFFFF"}`
		if _, err := pool.Exec(ctx, `
			INSERT INTO catalog_items (kind, slug, name, status, is_new, sort_order, spec)
			VALUES ($1, $2, 'Fixture Uji', $3, false, 999, $4::jsonb)`,
			fixture.kind, fixture.slug, fixture.status, spec); err != nil {
			t.Fatalf("menyisipkan fixture %s/%s: %v", fixture.kind, fixture.slug, err)
		}
	}
	t.Cleanup(func() {
		for _, fixture := range fixtureSlugs {
			_, _ = pool.Exec(context.Background(), `DELETE FROM catalog_items WHERE kind = $1 AND slug = $2`, fixture.kind, fixture.slug)
		}
	})

	handler := NewHandler(Config{Logger: discardLogger(), Catalog: store})
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", first.Code, first.Body.String())
	}

	var payload catalogResponse
	if err := json.Unmarshal(first.Body.Bytes(), &payload); err != nil {
		t.Fatalf("respons bukan JSON valid: %v", err)
	}
	if payload.SchemaVersion != 1 || payload.Renderer.StripSpec != 2 || payload.Renderer.LookSpec != 1 ||
		payload.Renderer.FlipbookCoverSpec != 1 || payload.Renderer.VideoBackgroundSpec != 1 {
		t.Fatalf("envelope = %#v", payload)
	}

	counts := map[string]int{}
	order := map[string]int{"strip_design": 0, "paper": 1, "filter": 2, "background": 3, "flipbook_cover": 4, "video_background": 5}
	lastKindOrder := -1
	lastSort := map[string]int{}
	lastSlug := map[string]string{}
	for _, item := range payload.Items {
		counts[item.Kind]++
		kindOrder := order[item.Kind]
		if kindOrder < lastKindOrder {
			t.Fatalf("urutan kind tidak sesuai pada %s/%s", item.Kind, item.Slug)
		}
		if kindOrder > lastKindOrder {
			lastKindOrder = kindOrder
		}
		if previous, ok := lastSort[item.Kind]; ok && item.SortOrder < previous {
			t.Fatalf("sort_order tidak menaik untuk %s", item.Kind)
		}
		if item.SortOrder == lastSort[item.Kind] && item.Slug <= lastSlug[item.Kind] {
			t.Fatalf("slug tidak menaik pada sort_order sama untuk %s", item.Kind)
		}
		lastSort[item.Kind] = item.SortOrder
		lastSlug[item.Kind] = item.Slug
		for _, fixture := range fixtureSlugs {
			if item.Kind == fixture.kind && item.Slug == fixture.slug {
				t.Fatalf("item %s (%s) tidak boleh terbit", fixture.slug, fixture.status)
			}
		}
	}
	wantCounts := map[string]int{"strip_design": 16, "paper": 4, "filter": 8, "background": 12, "flipbook_cover": 8, "video_background": 6}
	for kind, want := range wantCounts {
		if counts[kind] != want {
			t.Fatalf("jumlah %s = %d, want %d", kind, counts[kind], want)
		}
	}
	if len(payload.Items) != 54 {
		t.Fatalf("total item = %d, want 54", len(payload.Items))
	}
	if payload.Items[0].Kind != "strip_design" || payload.Items[0].Slug != "klasik-kertas" {
		t.Fatalf("item pertama = %s/%s", payload.Items[0].Kind, payload.Items[0].Slug)
	}

	etag := first.Header().Get("ETag")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	request.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, request)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Fatalf("revalidasi ETag: status = %d body = %q", second.Code, second.Body.String())
	}
}

func TestPostgresFeedbackIntegration(t *testing.T) {
	pool := openIntegrationPool(t)
	ctx := context.Background()
	store := NewPostgresStore(pool)

	handler := NewHandler(Config{Logger: discardLogger(), Feedback: store})
	body := `{"category":"saran","message":"Pesan uji integrasi S5","contact":"uji@example.invalid","media_reference":"desain klasik-kertas"}`
	response := postFeedback(handler, body, "application/json", "192.0.2.99:5000", nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", response.Code, response.Body.String())
	}
	var payload feedbackResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "received" || payload.ID == "" {
		t.Fatalf("payload = %#v", payload)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM feedback_tickets WHERE id = $1`, payload.ID)
	})

	var category, message, status string
	var contact, mediaReference *string
	if err := pool.QueryRow(ctx, `
		SELECT category, message, contact, media_reference, status
		FROM feedback_tickets WHERE id = $1`, payload.ID).
		Scan(&category, &message, &contact, &mediaReference, &status); err != nil {
		t.Fatalf("membaca baris masukan: %v", err)
	}
	if category != "saran" || message != "Pesan uji integrasi S5" || status != "new" {
		t.Fatalf("row = %q %q %q", category, message, status)
	}
	if contact == nil || *contact != "uji@example.invalid" || mediaReference == nil || *mediaReference != "desain klasik-kertas" {
		t.Fatalf("contact/media = %v %v", contact, mediaReference)
	}

	rows, err := pool.Query(ctx, `
		SELECT column_name FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'feedback_tickets'`)
	if err != nil {
		t.Fatalf("membaca kolom: %v", err)
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	wantColumns := []string{"id", "category", "message", "contact", "media_reference", "status", "created_at"}
	if len(columns) != len(wantColumns) {
		t.Fatalf("kolom = %#v", columns)
	}
	for _, column := range wantColumns {
		if !columns[column] {
			t.Fatalf("kolom %s tidak ada di %#v", column, columns)
		}
	}
	for _, forbidden := range []string{"ip", "user_agent", "cookie", "token", "referer"} {
		if strings.Contains(strings.Join(mapKeys(columns), ","), forbidden) {
			t.Fatalf("kolom terlarang %s ditemukan", forbidden)
		}
	}
}

func mapKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}
