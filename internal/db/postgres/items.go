package postgresdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"clyp.app/backend/internal/sessions"
)

type itemRepository struct {
	store *Store
}

var _ sessions.ItemRepository = itemRepository{}

func (r itemRepository) Create(ctx context.Context, item sessions.Item) error {
	if err := item.Validate(); err != nil {
		return err
	}

	err := r.store.queries.CreateItem(ctx, CreateItemParams{
		ID:          item.ID,
		ShareID:     item.ShareID,
		Kind:        string(item.Kind),
		Name:        item.Name,
		ContentType: item.ContentType,
		Size:        item.Size,
		StorageKey:  item.StorageKey,
		TextContent: item.Text,
		CreatedAt:   timestamp(item.CreatedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return sessions.ErrItemConflict
		}
		return fmt.Errorf("postgresdb: create item: %w", err)
	}
	return nil
}

func (r itemRepository) GetByID(ctx context.Context, id string) (sessions.Item, error) {
	row, err := r.store.queries.GetItem(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessions.Item{}, sessions.ErrItemNotFound
		}
		return sessions.Item{}, fmt.Errorf("postgresdb: get item: %w", err)
	}
	return itemFromRow(row)
}

func (r itemRepository) ListByShare(ctx context.Context, shareID string) ([]sessions.Item, error) {
	rows, err := r.store.queries.ListItemsByShare(ctx, shareID)
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list items: %w", err)
	}

	items := make([]sessions.Item, 0, len(rows))
	for _, row := range rows {
		item, err := itemFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (r itemRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteItemsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("postgresdb: delete items: %w", err)
	}
	return nil
}

func itemFromRow(row Item) (sessions.Item, error) {
	item := sessions.Item{
		ID:          row.ID,
		ShareID:     row.ShareID,
		Kind:        sessions.ItemKind(row.Kind),
		Name:        row.Name,
		ContentType: row.ContentType,
		Size:        row.Size,
		StorageKey:  row.StorageKey,
		Text:        row.TextContent,
		CreatedAt:   timeFromTimestamp(row.CreatedAt),
	}
	if err := item.Validate(); err != nil {
		return sessions.Item{}, fmt.Errorf("postgresdb: invalid stored item %q: %w", row.ID, err)
	}
	return item, nil
}
