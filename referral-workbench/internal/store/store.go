// Package store is the application's persistence: coordinator reviews and task operations in Postgres, with the
// schema migrations and demo data that go with them, and a Redis cache for data that can always be rebuilt.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// Store holds a pool of Postgres connections. It is safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to Postgres and checks the connection, so a wrong URL or password, or an unreachable database,
// fails at startup with a clear error instead of on the first request. Migrations run just before this and already
// need the database, so the app cannot start without it. Once running, a database outage shows as /readyz
// failing and 503 responses, and the pool reconnects by itself when the database returns.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}

	cfg.MaxConns = 10
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}

	// Bounded, so an unreachable host cannot hang startup.
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}

	return &Store{
		pool: pool,
	}, nil
}

// Close releases the pool's connections.
func (s *Store) Close() {
	s.pool.Close()
}

// Cache is a Redis cache for data that can always be rebuilt. Nothing authoritative is kept in it, so
// losing it, or losing the connection, costs speed and never data. The client uses short timeouts and no retries,
// so an outage adds at most a fraction of a second to a request instead of hanging it.
type Cache struct {
	client *redis.Client
}

// cacheTimeout bounds every Redis operation: connecting, reading and writing.
const cacheTimeout = 250 * time.Millisecond

// OpenCache prepares a Redis client for redisURL (redis://[:password@]host:port[/db]).
// It does not connect: the app must start and serve even when Redis is down,
// so the first command makes the connection and reports any failure to its caller.
func OpenCache(redisURL string) (*Cache, error) {
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		// The parser's own error can quote the URL, password included, and this message reaches the startup log.
		return nil, errors.New("REDIS_URL is not a valid redis:// or rediss:// URL")
	}
	options.DialTimeout = cacheTimeout
	options.ReadTimeout = cacheTimeout
	options.WriteTimeout = cacheTimeout
	options.MaxRetries = -1   // no command retries: a failing cache must not make a request slower than the platform would
	options.DialerRetries = 1 // the client's default is 5 connection attempts, which turns 250 ms into about 1.6 s
	options.PoolSize = 10
	return &Cache{client: redis.NewClient(options)}, nil
}

// Get returns the value stored under key. found is false when there is none, which is not an error.
func (c *Cache) Get(ctx context.Context, key string) (value []byte, found bool, err error) {
	value, err = c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return value, true, nil
}

// Set stores value under key for ttl. A time to live is required: an entry that never expires would have no bound
// on how stale it can get.
func (c *Cache) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("a cache entry needs a positive time to live")
	}
	return c.client.Set(ctx, key, value, ttl).Err()
}

// Ping reports whether Redis is reachable. It is for diagnostics only; readiness deliberately ignores Redis.
func (c *Cache) Ping(ctx context.Context) error { return c.client.Ping(ctx).Err() }

// Close releases the client's connections.
func (c *Cache) Close() error { return c.client.Close() }
