package httpapi

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore mengimplementasikan CatalogLister dan FeedbackStore.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) ListPublished(ctx context.Context) ([]CatalogItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT kind, slug, name, is_new, sort_order, spec
		FROM catalog_items
		WHERE status = 'published'
		ORDER BY CASE kind
			WHEN 'strip_design' THEN 0
			WHEN 'paper' THEN 1
			WHEN 'filter' THEN 2
			WHEN 'background' THEN 3
			WHEN 'flipbook_cover' THEN 4
			WHEN 'video_background' THEN 5
			ELSE 6
		END, sort_order ASC, slug ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]CatalogItem, 0)
	for rows.Next() {
		var item CatalogItem
		var spec []byte
		if err := rows.Scan(&item.Kind, &item.Slug, &item.Name, &item.IsNew, &item.SortOrder, &spec); err != nil {
			return nil, err
		}
		item.Spec = json.RawMessage(append([]byte(nil), spec...))
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *PostgresStore) InsertFeedback(ctx context.Context, input FeedbackInput) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO feedback_tickets (category, message, contact, media_reference)
		VALUES ($1, $2, $3, $4)
		RETURNING id::text`,
		input.Category, input.Message, input.Contact, input.MediaReference,
	).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, nil
}
