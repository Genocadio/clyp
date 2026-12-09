package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

const postgresBrokerChannel = "clyp_signaling_v1"

// PostgresBroker uses PostgreSQL LISTEN/NOTIFY for signaling fan-out. It does
// not persist signaling payloads; notifications are short-lived relay hints.
type PostgresBroker struct {
	pool *pgxpool.Pool
	mu   sync.Mutex
	subs map[string]map[uint64]func(BrokerEvent)
	next uint64
	stop context.CancelFunc
	done chan struct{}
}

func NewPostgresBroker(ctx context.Context, databaseURL string) (*PostgresBroker, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("signaling: parse PostgreSQL broker URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("signaling: create PostgreSQL broker pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("signaling: ping PostgreSQL broker: %w", err)
	}

	listenerCtx, stop := context.WithCancel(context.Background())
	broker := &PostgresBroker{
		pool: pool,
		subs: make(map[string]map[uint64]func(BrokerEvent)),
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
		return fmt.Errorf("signaling: acquire PostgreSQL listener: %w", err)
	}
	if _, err := conn.Exec(ctx, "LISTEN "+postgresBrokerChannel); err != nil {
		conn.Release()
		return fmt.Errorf("signaling: listen for PostgreSQL notifications: %w", err)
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
		return fmt.Errorf("signaling: encode broker event: %w", err)
	}
	if len(payload) > 7800 {
		return errors.New("signaling: broker event exceeds PostgreSQL notify payload limit")
	}
	_, err = b.pool.Exec(ctx,
		"SELECT pg_notify($1, $2)",
		postgresBrokerChannel,
		string(payload),
	)
	if err != nil {
		return fmt.Errorf("signaling: publish PostgreSQL notification: %w", err)
	}
	return nil
}

func (b *PostgresBroker) Subscribe(ctx context.Context, sessionID string, fn func(BrokerEvent)) (context.CancelFunc, error) {
	b.mu.Lock()
	id := b.next
	b.next++
	if b.subs[sessionID] == nil {
		b.subs[sessionID] = make(map[uint64]func(BrokerEvent))
	}
	b.subs[sessionID][id] = fn
	b.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs[sessionID], id)
			if len(b.subs[sessionID]) == 0 {
				delete(b.subs, sessionID)
			}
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
	subs := make([]func(BrokerEvent), 0, len(b.subs[event.SessionID]))
	for _, fn := range b.subs[event.SessionID] {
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
