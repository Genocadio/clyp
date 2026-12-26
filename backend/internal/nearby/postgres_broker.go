package nearby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

const postgresBrokerChannel = "clyp_nearby_v1"

// BrokerEvent carries ephemeral nearby presence and invite messages across
// cloud API instances. Nothing is persisted in the database.
type BrokerEvent struct {
	Type           string      `json:"type"`
	OriginInstance string      `json:"origin_instance"`
	GroupKey       string      `json:"group_key,omitempty"`
	Device         *DeviceInfo `json:"device,omitempty"`
	DeviceID       string      `json:"device_id,omitempty"`
	TargetID       string      `json:"target_id,omitempty"`
	FromName       string      `json:"from_name,omitempty"`
	FromDeviceType string      `json:"from_device_type,omitempty"`
	Mode           string      `json:"mode,omitempty"`
	Code           string      `json:"code,omitempty"`
	FileCount      int         `json:"file_count,omitempty"`
	Accepted       *bool       `json:"accepted,omitempty"`
}

// Broker fans out nearby presence and invite events across multiple API
// processes in cloud mode. Local mode runs single-process with no broker.
type Broker interface {
	Publish(context.Context, BrokerEvent) error
	Subscribe(context.Context, func(BrokerEvent)) (context.CancelFunc, error)
	Close() error
}

type inMemoryBroker struct {
	mu   sync.Mutex
	subs map[uint64]func(BrokerEvent)
	next uint64
}

// NewInMemoryBroker returns an in-process broker for multi-instance tests.
func NewInMemoryBroker() Broker {
	return &inMemoryBroker{subs: make(map[uint64]func(BrokerEvent))}
}

func (b *inMemoryBroker) Publish(ctx context.Context, event BrokerEvent) error {
	b.mu.Lock()
	subs := make([]func(BrokerEvent), 0, len(b.subs))
	for _, fn := range b.subs {
		subs = append(subs, fn)
	}
	b.mu.Unlock()
	for _, fn := range subs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fn(event)
	}
	return nil
}

func (b *inMemoryBroker) Subscribe(ctx context.Context, fn func(BrokerEvent)) (context.CancelFunc, error) {
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = fn
	b.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, id)
			b.mu.Unlock()
		})
	}
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return cancel, nil
}

func (b *inMemoryBroker) Close() error { return nil }

// PostgresBroker uses PostgreSQL LISTEN/NOTIFY to synchronize nearby presence
// and invites across cloud API instances without persisting ephemeral state.
type PostgresBroker struct {
	pool *pgxpool.Pool
	mu   sync.Mutex
	subs map[uint64]func(BrokerEvent)
	next uint64
	stop context.CancelFunc
	done chan struct{}
}

func NewPostgresBroker(ctx context.Context, databaseURL string) (*PostgresBroker, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("nearby: parse PostgreSQL broker URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("nearby: create PostgreSQL broker pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("nearby: ping PostgreSQL broker: %w", err)
	}

	listenerCtx, stop := context.WithCancel(context.Background())
	broker := &PostgresBroker{
		pool: pool,
		subs: make(map[uint64]func(BrokerEvent)),
		stop: stop,
		done: make(chan struct{}),
	}
	if err := broker.startListener(listenerCtx); err != nil {
		stop()
		pool.Close()
		return nil, err
	}
	return broker, nil
}

func (b *PostgresBroker) startListener(ctx context.Context) error {
	conn, err := b.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("nearby: acquire PostgreSQL listener: %w", err)
	}
	if _, err := conn.Exec(ctx, "LISTEN "+postgresBrokerChannel); err != nil {
		conn.Release()
		return fmt.Errorf("nearby: listen for PostgreSQL notifications: %w", err)
	}
	go func() {
		defer close(b.done)
		defer conn.Release()
		for {
			notification, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				return
			}
			var event BrokerEvent
			if err := json.Unmarshal([]byte(notification.Payload), &event); err != nil {
				continue
			}
			b.dispatch(event)
		}
	}()
	return nil
}

func (b *PostgresBroker) Publish(ctx context.Context, event BrokerEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("nearby: encode broker event: %w", err)
	}
	if len(payload) > 7800 {
		return errors.New("nearby: broker event exceeds PostgreSQL notify payload limit")
	}
	_, err = b.pool.Exec(ctx, "SELECT pg_notify($1, $2)", postgresBrokerChannel, string(payload))
	if err != nil {
		return fmt.Errorf("nearby: publish PostgreSQL notification: %w", err)
	}
	return nil
}

func (b *PostgresBroker) Subscribe(ctx context.Context, fn func(BrokerEvent)) (context.CancelFunc, error) {
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = fn
	b.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, id)
			b.mu.Unlock()
		})
	}
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return cancel, nil
}

func (b *PostgresBroker) dispatch(event BrokerEvent) {
	b.mu.Lock()
	subs := make([]func(BrokerEvent), 0, len(b.subs))
	for _, fn := range b.subs {
		subs = append(subs, fn)
	}
	b.mu.Unlock()
	for _, fn := range subs {
		fn(event)
	}
}

func (b *PostgresBroker) Close() error {
	if b.stop != nil {
		b.stop()
	}
	<-b.done
	b.pool.Close()
	return nil
}
