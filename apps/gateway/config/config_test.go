package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stawilabs/chat/apps/gateway/config"
)

func TestGatewayConfig_Validate(t *testing.T) {
	t.Run("valid configuration", func(t *testing.T) {
		cfg := validGatewayConfig()
		err := cfg.Validate()
		require.NoError(t, err)
	})

	t.Run("ChatServiceURI cannot be empty", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.ChatServiceURI = ""
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ChatServiceURI")
	})

	t.Run("MaxConnectionsPerDevice must be >= 1", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.MaxConnectionsPerDevice = 0
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MaxConnectionsPerDevice")
	})

	t.Run("ConnectionTimeoutSec must be > 0", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.ConnectionTimeoutSec = 0
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ConnectionTimeoutSec")
	})

	t.Run("HeartbeatIntervalSec must be > 0", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.HeartbeatIntervalSec = 0
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "HeartbeatIntervalSec")
	})

	t.Run("ConnectionTimeoutSec must be > HeartbeatIntervalSec", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.ConnectionTimeoutSec = 30
		cfg.HeartbeatIntervalSec = 30
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ConnectionTimeoutSec")
		assert.Contains(t, err.Error(), "HeartbeatIntervalSec")

		// Also test when timeout < heartbeat
		cfg.ConnectionTimeoutSec = 20
		cfg.HeartbeatIntervalSec = 30
		err = cfg.Validate()
		require.Error(t, err)
	})

	t.Run("MaxEventsPerSecond must be > 0", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.MaxEventsPerSecond = 0
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MaxEventsPerSecond")
	})

	t.Run("resource tuning fields must be positive", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.MaxEventBurst = 0
		cfg.ConnectionPoolExpectedDevices = 0
		cfg.ConnectionPoolMinSize = 0
		cfg.DispatchBufferSize = 0
		cfg.DispatchTimeoutMs = 0
		cfg.ResumeReplayRoomPageSize = 0
		cfg.ResumeReplayHistoryPageSize = 0
		cfg.ResumeReplayMaxRooms = 0
		cfg.ResumeReplayMaxEvents = 0

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MaxEventBurst")
		assert.Contains(t, err.Error(), "ConnectionPoolExpectedDevices")
		assert.Contains(t, err.Error(), "ConnectionPoolMinSize")
		assert.Contains(t, err.Error(), "DispatchBufferSize")
		assert.Contains(t, err.Error(), "DispatchTimeoutMs")
		assert.Contains(t, err.Error(), "ResumeReplayRoomPageSize")
		assert.Contains(t, err.Error(), "ResumeReplayHistoryPageSize")
		assert.Contains(t, err.Error(), "ResumeReplayMaxRooms")
		assert.Contains(t, err.Error(), "ResumeReplayMaxEvents")
	})

	t.Run("ShardID must be >= 0", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.ShardID = -1
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ShardID")
	})

	t.Run("CacheURI cannot be empty", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.CacheURI = ""
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "CacheURI")
	})

	t.Run("CacheURI must have valid scheme", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.CacheURI = "invalid://localhost:6379"
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "CacheURI")
		assert.Contains(t, err.Error(), "invalid scheme")
	})

	t.Run("valid cache URI schemes", func(t *testing.T) {
		validSchemes := []string{
			"redis://localhost:6379",
			"nats://localhost:4222",
			"mem://cache",
		}

		for _, uri := range validSchemes {
			cfg := validGatewayConfig()
			cfg.CacheURI = uri
			err := cfg.Validate()
			require.NoError(t, err, "should accept valid cache URI: %s", uri)
		}
	})

	t.Run("QueueOfflineEventDeliveryURI must be valid", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.QueueOfflineEventDeliveryURI = "invalid://queue"
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "QueueOfflineEventDeliveryURI")
	})

	t.Run("QueueGatewayEventDeliveryURI must be valid", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.QueueGatewayEventDeliveryURI = ""
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "QueueGatewayEventDeliveryURI")
	})

	t.Run("multiple validation errors", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.ChatServiceURI = ""
		cfg.MaxConnectionsPerDevice = 0
		cfg.MaxEventsPerSecond = 0
		err := cfg.Validate()
		require.Error(t, err)
		// Should contain multiple errors
		assert.Contains(t, err.Error(), "ChatServiceURI")
		assert.Contains(t, err.Error(), "MaxConnectionsPerDevice")
		assert.Contains(t, err.Error(), "MaxEventsPerSecond")
	})
}

func validGatewayConfig() config.GatewayConfig {
	return config.GatewayConfig{
		ChatServiceURI:                "127.0.0.1:7010",
		DeviceServiceURI:              "device.api.stawi.org:443",
		MaxConnectionsPerDevice:       1,
		ConnectionTimeoutSec:          300,
		HeartbeatIntervalSec:          30,
		MaxEventsPerSecond:            100,
		MaxEventBurst:                 20,
		ConnectionPoolExpectedDevices: 128,
		ConnectionPoolMinSize:         256,
		DispatchBufferSize:            16,
		DispatchTimeoutMs:             100,
		ResumeReplayRoomPageSize:      50,
		ResumeReplayHistoryPageSize:   50,
		ResumeReplayMaxRooms:          250,
		ResumeReplayMaxEvents:         1000,
		CacheName:                     "defaultCache",
		CacheURI:                      "redis://localhost:6379",
		CacheCredentialsFile:          "",
		QueueOfflineEventDeliveryName: "offline.event.delivery",
		QueueOfflineEventDeliveryURI:  "mem://offline.device.event.delivery",
		QueueGatewayEventDeliveryName: "gateway.event.delivery",
		QueueGatewayEventDeliveryURI:  "mem://gateway.event.delivery",
		ShardID:                       0,
		TotalShards:                   1,
	}
}

// TestGatewayConfig_DeployedBackendsAreShared: staging and production refuse an
// in-memory cache or queue; development keeps them.
func TestGatewayConfig_DeployedBackendsAreShared(t *testing.T) {
	deployed := func(env string) config.GatewayConfig {
		cfg := validGatewayConfig()
		cfg.ServiceEnvironment = env
		cfg.QueueOfflineEventDeliveryURI = "nats://core-queue:4222?subject=svc.chat.offline"
		cfg.QueueGatewayEventDeliveryURI = "nats://core-queue:4222?subject=svc.chat.gateway.%d"
		return cfg
	}
	testCases := []struct {
		name    string
		mutate  func(cfg *config.GatewayConfig)
		wantErr string
	}{
		{"mem cache", func(c *config.GatewayConfig) { c.CacheURI = "mem://cache" }, "CACHE_URI"},
		{"memory cache", func(c *config.GatewayConfig) { c.CacheURI = "memory://cache" }, "CACHE_URI"},
		{"offline queue", func(c *config.GatewayConfig) { c.QueueOfflineEventDeliveryURI = "mem://o" },
			"QUEUE_OFFLINE_EVENT_DELIVERY_URI"},
		{"gateway delivery queue", func(c *config.GatewayConfig) { c.QueueGatewayEventDeliveryURI = "mem://g.%d" },
			"QUEUE_GATEWAY_EVENT_DELIVERY_URI"},
	}
	for _, env := range []string{"staging", "production", "prod"} {
		t.Run(env+" accepts shared backends", func(t *testing.T) {
			cfg := deployed(env)
			require.NoError(t, cfg.Validate())
		})
		for _, tc := range testCases {
			t.Run(env+" refuses "+tc.name, func(t *testing.T) {
				cfg := deployed(env)
				tc.mutate(&cfg)
				require.ErrorContains(t, cfg.Validate(), tc.wantErr)
			})
		}
	}
	t.Run("development may run in memory", func(t *testing.T) {
		cfg := validGatewayConfig()
		cfg.CacheURI = "mem://cache"
		require.NoError(t, cfg.Validate())
	})
}
