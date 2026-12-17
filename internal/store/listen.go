package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Listen subscribes to a PostgreSQL NOTIFY channel on a connection of its own
// and sends on the returned channel whenever something is notified, and once
// after every reconnect (a notification may have been missed meanwhile). The
// channel has room for one pending wake-up and sends never block. It closes
// when ctx ends. SQLite has no notifications: Listen returns an error.
func (db *DB) Listen(ctx context.Context, channel string) (<-chan struct{}, error) {
	if !db.PG() {
		return nil, errors.New("store: LISTEN needs PostgreSQL")
	}
	conn, err := pgx.ConnectConfig(ctx, db.pg)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	out := make(chan struct{}, 1)
	wake := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(out)
		backoff := 200 * time.Millisecond
		for ctx.Err() == nil {
			if conn == nil {
				c, err := pgx.ConnectConfig(ctx, db.pg)
				if err == nil {
					_, err = c.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize())
					if err != nil {
						_ = c.Close(ctx)
					}
				}
				if err != nil {
					select {
					case <-ctx.Done():
						return
					case <-time.After(backoff):
					}
					backoff = min(backoff*2, 10*time.Second)
					continue
				}
				conn, backoff = c, 200*time.Millisecond
				wake()
			}
			if _, err := conn.WaitForNotification(ctx); err != nil {
				_ = conn.Close(context.WithoutCancel(ctx))
				conn = nil
				continue
			}
			wake()
		}
		if conn != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
		}
	}()
	return out, nil
}
