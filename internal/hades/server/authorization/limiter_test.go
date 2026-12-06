package authorization

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alipourhabibi/Hades/config"
	"github.com/alipourhabibi/Hades/internal/hades/cache"
	"github.com/alipourhabibi/Hades/utils/log"
)

func limiterServer(t *testing.T, c cache.Cache) *Server {
	t.Helper()
	logger, err := log.NewWithConfig(config.Logger{Level: "error", Output: "stdout"})
	require.NoError(t, err)
	return &Server{logger: logger, cache: c}
}

// The bucket is keyed by the peer string as connect gives it, host:port.
// So a second port of the same host gets its own bucket.
func TestBearerLimiterCountsPerPeer(t *testing.T) {
	mem := cache.NewMemoryCache()
	t.Cleanup(func() { _ = mem.Close() })
	s := limiterServer(t, mem)
	ctx := context.Background()

	// 300 is written out so a change to the limit has to change this test.
	for i := range 300 {
		require.NoError(t, s.limitBearerAttempts(ctx, "10.0.0.1:5000", "p"), "call %d", i+1)
	}
	err := s.limitBearerAttempts(ctx, "10.0.0.1:5000", "p")
	assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))

	assert.NoError(t, s.limitBearerAttempts(ctx, "10.0.0.1:5001", "p"))
}

type brokenCache struct{ cache.Cache }

func (brokenCache) Allow(context.Context, string, int64, time.Duration) (bool, error) {
	return false, errors.New("cache down")
}

// The limiter fails open: no cache, or a cache that cannot answer, lets
// every call through.
func TestBearerLimiterFailsOpen(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]cache.Cache{"nil": nil, "broken": brokenCache{}} {
		t.Run(name, func(t *testing.T) {
			s := limiterServer(t, c)
			for range 301 {
				require.NoError(t, s.limitBearerAttempts(ctx, "10.0.0.1:5000", "p"))
			}
		})
	}
}
