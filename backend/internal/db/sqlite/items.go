package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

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
	if item.Delivery == sessions.DeliveryDirect {
		err := r.store.queries.CreateDirectItem(ctx, CreateDirectItemParams{
			ID:                    item.ID,
			ShareID:               item.ShareID,
			TransferID:            item.TransferID,
			Name:                  item.Name,
			ContentType:           item.ContentType,
			Size:                  item.Size,
			Sha256:                item.SHA256,
			RecipientCapabilityID: item.RecipientCapabilityID,
			CreatedAt:             millis(item.CreatedAt),
		})
		if err != nil {
			if isUniqueViolation(err) {
				return sessions.ErrItemConflict
			}
			return fmt.Errorf("sqlitedb: create direct item: %w", err)
		}
		return nil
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
		CreatedAt:   millis(item.CreatedAt),
		Sha256:      item.SHA256,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return sessions.ErrItemConflict
		}
		return fmt.Errorf("sqlitedb: create item: %w", err)
	}
	return nil
}

func (r itemRepository) GetByID(ctx context.Context, id string) (sessions.Item, error) {
	row, err := r.store.queries.GetItem(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			directRow, directErr := r.store.queries.GetDirectItem(ctx, id)
			if errors.Is(directErr, sql.ErrNoRows) {
				return sessions.Item{}, sessions.ErrItemNotFound
			}
			if directErr != nil {
				return sessions.Item{}, fmt.Errorf("sqlitedb: get direct item: %w", directErr)
			}
			return directItemFromRow(directRow)
		}
		return sessions.Item{}, fmt.Errorf("sqlitedb: get item: %w", err)
	}
	return itemFromRow(row)
}

func (r itemRepository) GetByTransferID(ctx context.Context, transferID string) (sessions.Item, error) {
	row, err := r.store.queries.GetDirectItemByTransferID(ctx, transferID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessions.Item{}, sessions.ErrItemNotFound
		}
		return sessions.Item{}, fmt.Errorf("sqlitedb: get direct item by transfer: %w", err)
	}
	return directItemFromRow(row)
}

func (r itemRepository) FindServerFileByHash(ctx context.Context, shareID, sha256 string, size int64) (sessions.Item, error) {
	row, err := r.store.queries.FindServerFileByHash(ctx, FindServerFileByHashParams{ShareID: shareID, Sha256: sha256, Size: size})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessions.Item{}, sessions.ErrItemNotFound
		}
		return sessions.Item{}, fmt.Errorf("sqlitedb: find file item by hash: %w", err)
	}
	return itemFromRow(row)
}

func (r itemRepository) ListByShare(ctx context.Context, shareID string) ([]sessions.Item, error) {
	rows, err := r.store.queries.ListItemsByShare(ctx, shareID)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list items: %w", err)
	}

	items := make([]sessions.Item, 0, len(rows))
	for _, row := range rows {
		item, err := itemFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	directRows, err := r.store.queries.ListDirectItemsByShare(ctx, shareID)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list direct items: %w", err)
	}
	for _, row := range directRows {
		item, err := directItemFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return items, nil
}

func (r itemRepository) DeleteByID(ctx context.Context, id string) error {
	result, err := r.store.queries.db.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("sqlitedb: delete item: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlitedb: read item delete result: %w", err)
	}
	if affected == 0 {
		result, err = r.store.queries.db.ExecContext(ctx, `DELETE FROM direct_items WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("sqlitedb: delete direct item: %w", err)
		}
		affected, err = result.RowsAffected()
		if err != nil {
			return fmt.Errorf("sqlitedb: read direct item delete result: %w", err)
		}
		if affected == 0 {
			return sessions.ErrItemNotFound
		}
	}
	return nil
}

func (r itemRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteDirectItemsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete direct items: %w", err)
	}
	if err := r.store.queries.DeleteItemsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete items: %w", err)
	}
	return nil
}

func itemFromRow(row Item) (sessions.Item, error) {
	item := sessions.Item{
		ID:          row.ID,
		ShareID:     row.ShareID,
		Kind:        sessions.ItemKind(row.Kind),
		Delivery:    sessions.DeliveryServer,
		Name:        row.Name,
		ContentType: row.ContentType,
		Size:        row.Size,
		StorageKey:  row.StorageKey,
		Text:        row.TextContent,
		SHA256:      row.Sha256,
		CreatedAt:   timeFromMillis(row.CreatedAt),
	}
	if err := item.Validate(); err != nil {
		return sessions.Item{}, fmt.Errorf("sqlitedb: invalid stored item %q: %w", row.ID, err)
	}
	return item, nil
}

func directItemFromRow(row DirectItem) (sessions.Item, error) {
	item := sessions.Item{
		ID:                    row.ID,
		ShareID:               row.ShareID,
		Kind:                  sessions.ItemKindFile,
		Delivery:              sessions.DeliveryDirect,
		Name:                  row.Name,
		ContentType:           row.ContentType,
		Size:                  row.Size,
		TransferID:            row.TransferID,
		RecipientCapabilityID: row.RecipientCapabilityID,
		SHA256:                row.Sha256,
		CreatedAt:             timeFromMillis(row.CreatedAt),
	}
	if err := item.Validate(); err != nil {
		return sessions.Item{}, fmt.Errorf("sqlitedb: invalid stored direct item %q: %w", row.ID, err)
	}
	return item, nil
}
