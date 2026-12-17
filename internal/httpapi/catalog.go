package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	catalogSchemaVersion     = 1
	stripSpecVersion         = 2
	lookSpecVersion          = 1
	flipbookCoverSpecVersion = 1
	videoBackgroundSpecVer   = 1
)

// CatalogItem adalah satu item katalog yang dikirim ke klien.
type CatalogItem struct {
	Kind      string          `json:"kind"`
	Slug      string          `json:"slug"`
	Name      string          `json:"name"`
	IsNew     bool            `json:"is_new"`
	SortOrder int             `json:"sort_order"`
	Spec      json.RawMessage `json:"spec"`
}

type catalogRenderer struct {
	StripSpec           int `json:"strip_spec"`
	LookSpec            int `json:"look_spec"`
	FlipbookCoverSpec   int `json:"flipbook_cover_spec"`
	VideoBackgroundSpec int `json:"video_background_spec"`
}

type catalogResponse struct {
	SchemaVersion int             `json:"schema_version"`
	Renderer      catalogRenderer `json:"renderer"`
	Items         []CatalogItem   `json:"items"`
}

func (a *api) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Catalog == nil {
		writeError(w, r, http.StatusServiceUnavailable, "catalog_unavailable",
			"Katalog belum tersedia. Silakan coba lagi.", nil)
		return
	}

	items, err := a.cfg.Catalog.ListPublished(r.Context())
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "catalog_unavailable",
			"Katalog belum tersedia. Silakan coba lagi.", nil)
		return
	}
	if items == nil {
		items = []CatalogItem{}
	}

	normalized := make([]CatalogItem, len(items))
	for i, item := range items {
		if !json.Valid(item.Spec) {
			writeError(w, r, http.StatusServiceUnavailable, "catalog_unavailable",
				"Katalog belum tersedia. Silakan coba lagi.", nil)
			return
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, item.Spec); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "catalog_unavailable",
				"Katalog belum tersedia. Silakan coba lagi.", nil)
			return
		}
		item.Spec = json.RawMessage(append([]byte(nil), compact.Bytes()...))
		normalized[i] = item
	}

	response := catalogResponse{
		SchemaVersion: catalogSchemaVersion,
		Renderer: catalogRenderer{
			StripSpec:           stripSpecVersion,
			LookSpec:            lookSpecVersion,
			FlipbookCoverSpec:   flipbookCoverSpecVersion,
			VideoBackgroundSpec: videoBackgroundSpecVer,
		},
		Items: normalized,
	}
	body, err := json.Marshal(response)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error",
			"Terjadi kesalahan pada server.", nil)
		return
	}

	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`

	setJSONHeaders(w)
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.Header().Set("ETag", etag)

	if ifNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func ifNoneMatch(header, etag string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		value := strings.TrimSpace(candidate)
		if value == "*" {
			return true
		}
		value = strings.TrimPrefix(value, "W/")
		if value == etag {
			return true
		}
	}
	return false
}
