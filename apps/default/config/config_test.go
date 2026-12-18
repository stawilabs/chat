package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stawilabs/chat/apps/default/config"
)

func TestChatConfig_Validate(t *testing.T) {
	t.Run("valid configuration", func(t *testing.T) {
		cfg := validChatConfig()
		err := cfg.Validate()
		require.NoError(t, err)
	})

	t.Run("ShardCount must be > 0", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.ShardCount = 0
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ShardCount must be > 0")
	})

	t.Run("ShardCount must match gateway queue URIs", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.ShardCount = 3
		cfg.QueueGatewayEventDeliveryURI = []string{"mem://queue1", "mem://queue2"} // Only 2
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must match ShardCount")
	})

	t.Run("QueueDeviceEventDeliveryURI cannot be empty", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.QueueDeviceEventDeliveryURI = ""
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "QueueDeviceEventDeliveryURI")
	})

	t.Run("QueueDeviceEventDeliveryURI must have valid scheme", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.QueueDeviceEventDeliveryURI = "invalid://queue"
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid scheme")
	})

	t.Run("a bad scheme error never echoes the URI", func(t *testing.T) {
		for _, uri := range []string{"bogus://user:hunter2@host/queue", "user:hunter2@host/queue"} {
			cfg := validChatConfig()
			cfg.QueueDeviceEventDeliveryURI = uri
			err := cfg.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "QueueDeviceEventDeliveryURI")
			assert.NotContains(t, err.Error(), "hunter2")
			assert.NotContains(t, err.Error(), "host/queue")
		}
	})

	t.Run("valid queue schemes", func(t *testing.T) {
		validSchemes := []string{
			"mem://queue",
			"redis://localhost:6379/queue",
			"amqp://localhost:5672/queue",
			"nats://localhost:4222/queue",
			"kafka://localhost:9092/queue",
		}

		for _, uri := range validSchemes {
			cfg := validChatConfig()
			cfg.QueueDeviceEventDeliveryURI = uri
			err := cfg.Validate()
			require.NoError(t, err, "should accept valid URI: %s", uri)
		}
	})

	t.Run("multiple validation errors", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.ShardCount = 0
		cfg.QueueDeviceEventDeliveryURI = ""
		err := cfg.Validate()
		require.Error(t, err)
		// Should contain multiple errors
		assert.Contains(t, err.Error(), "ShardCount")
		assert.Contains(t, err.Error(), "QueueDeviceEventDeliveryURI")
	})

	t.Run("resource tuning fields must be positive", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.MaxDeliveryRetries = 0
		cfg.DeviceSearchPageSize = 0
		cfg.ProfileDeviceCacheTTLSeconds = 0
		cfg.ProfileDeviceCacheMaxEntries = 0
		cfg.DeviceReplayMaxEventsPerDevice = 0
		cfg.DeviceReplayRetentionHours = 0
		cfg.CallDirectMaxParticipants = 0
		cfg.CallMeshMaxParticipants = 0
		cfg.CallMaxVideoPublishers = 0

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MaxDeliveryRetries")
		assert.Contains(t, err.Error(), "DeviceSearchPageSize")
		assert.Contains(t, err.Error(), "ProfileDeviceCacheTTLSeconds")
		assert.Contains(t, err.Error(), "ProfileDeviceCacheMaxEntries")
		assert.Contains(t, err.Error(), "DeviceReplayMaxEventsPerDevice")
		assert.Contains(t, err.Error(), "DeviceReplayRetentionHours")
		assert.Contains(t, err.Error(), "CallDirectMaxParticipants")
		assert.Contains(t, err.Error(), "CallMeshMaxParticipants")
		assert.Contains(t, err.Error(), "CallMaxVideoPublishers")
	})

	t.Run("mesh call limit must not be smaller than direct call limit", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.CallDirectMaxParticipants = 3
		cfg.CallMeshMaxParticipants = 2

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "CallMeshMaxParticipants must be >=")
	})

	t.Run("video publisher limit must not exceed mesh call limit", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.CallMeshMaxParticipants = 4
		cfg.CallMaxVideoPublishers = 5

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "CallMaxVideoPublishers must be <=")
	})
}

func validChatConfig() config.ChatConfig {
	return config.ChatConfig{
		DeviceServiceURI:               "127.0.0.1:7020",
		NotificationServiceURI:         "127.0.0.1:7020",
		ProfileServiceURI:              "127.0.0.1:7003",
		TenancyServiceURI:              "127.0.0.1:7003",
		SystemAccessID:                 "test-access-id",
		QueueDeviceEventDeliveryName:   "device.event.delivery",
		QueueDeviceEventDeliveryURI:    "mem://device.event.delivery",
		QueueOfflineEventDeliveryName:  "offline.event.delivery",
		QueueOfflineEventDeliveryURI:   "mem://offline.device.event.delivery",
		QueueGatewayEventDeliveryName:  "gateway.event.delivery.%d",
		QueueGatewayEventDeliveryURI:   []string{"mem://gateway.event.delivery.0"},
		ShardCount:                     1,
		MaxDeliveryRetries:             5,
		DeviceSearchPageSize:           100,
		ProfileDeviceCacheTTLSeconds:   5,
		ProfileDeviceCacheMaxEntries:   512,
		DeviceReplayMaxEventsPerDevice: 1000,
		DeviceReplayRetentionHours:     168,
		CallDirectMaxParticipants:      2,
		CallMeshMaxParticipants:        6,
		CallMaxVideoPublishers:         5,
		QueueStawiFactsName:            "stawi.settlement.facts",
		QueueStawiFactsURI:             "mem://stawi.settlement.facts",
		QueueStawiDriftName:            "chat.room.subscription_drift",
		QueueStawiDriftURI:             "mem://chat.room.subscription_drift",
		StawiReconcileIntervalSeconds:  300,
		StawiRoomsEnabled:              true,
	}
}

func productionStawiConfig(env string) config.ChatConfig {
	cfg := validChatConfig()
	cfg.ServiceEnvironment = env
	cfg.SettlementServiceURI = "service-settlement.stawi.svc:80"
	cfg.QueueStawiFactsURI = "nats://core-queue:4222?jetstream=true&subject=svc.stawi.settlement.events"
	cfg.QueueStawiDriftURI = "nats://core-queue:4222?jetstream=true&subject=svc.chat.facts.room_subscription_drift"
	cfg.QueueDeviceEventDeliveryURI = "nats://core-queue:4222?jetstream=true&subject=svc.chat.device"
	cfg.QueueOfflineEventDeliveryURI = "nats://core-queue:4222?jetstream=true&subject=svc.chat.offline"
	cfg.QueueGatewayEventDeliveryURI = []string{"nats://core-queue:4222?jetstream=true&subject=svc.chat.gateway.0"}
	cfg.QueueDeadLetterURI = "nats://core-queue:4222?jetstream=true&subject=svc.chat.dead_letter"
	cfg.QueueRoomEventPublishedName = "chat.room.event.published"
	cfg.QueueRoomEventPublishedURI = "nats://core-queue:4222?jetstream=true&subject=svc.chat.room_event"
	cfg.EventsQueueURL = "nats://core-queue:4222?jetstream=true&subject=svc.chat.internal"
	return cfg
}

// TestChatConfig_DeployedQueuesAreDurable: staging and production refuse any
// in-memory queue; development keeps them.
func TestChatConfig_DeployedQueuesAreDurable(t *testing.T) {
	testCases := []struct {
		name    string
		mutate  func(cfg *config.ChatConfig)
		wantErr string
	}{
		{"device delivery", func(c *config.ChatConfig) { c.QueueDeviceEventDeliveryURI = "mem://d" },
			"QUEUE_DEVICE_EVENT_DELIVERY_URI"},
		{"offline delivery", func(c *config.ChatConfig) { c.QueueOfflineEventDeliveryURI = "mem://o" },
			"QUEUE_OFFLINE_EVENT_DELIVERY_URI"},
		{"gateway delivery shard", func(c *config.ChatConfig) { c.QueueGatewayEventDeliveryURI = []string{"mem://g"} },
			"QUEUE_GATEWAY_EVENT_DELIVERY_URI[0]"},
		{"dead letter", func(c *config.ChatConfig) { c.QueueDeadLetterURI = "mem://dl" },
			"QUEUE_DEAD_LETTER_URI"},
		{"room event facts", func(c *config.ChatConfig) { c.QueueRoomEventPublishedURI = "mem://f" },
			"QUEUE_ROOM_EVENT_PUBLISHED_URI"},
		{"frame events queue", func(c *config.ChatConfig) { c.EventsQueueURL = "" },
			"EVENTS_QUEUE_URL"},
	}
	for _, env := range []string{"staging", "production"} {
		for _, tc := range testCases {
			t.Run(env+" refuses in-memory "+tc.name, func(t *testing.T) {
				cfg := productionStawiConfig(env)
				tc.mutate(&cfg)
				require.ErrorContains(t, cfg.Validate(), tc.wantErr)
			})
		}
	}
	t.Run("the setup job is not held to the serving queues", func(t *testing.T) {
		cfg := productionStawiConfig("production")
		cfg.QueueDeviceEventDeliveryURI = "mem://d"
		cfg.DatabaseMigrate = true
		require.NoError(t, cfg.Validate())
	})
	t.Run("the setup Job (argv setup migrate, i.e. setup mode) is not held to the serving queues", func(t *testing.T) {
		cfg := productionStawiConfig("production")
		cfg.QueueDeviceEventDeliveryURI = "mem://d"
		cfg.EventsQueueURL = "mem://frame.events.migrate"
		cfg.DoSetup = true
		require.NoError(t, cfg.Validate())
	})
	t.Run("development may use in-memory queues", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.QueueDeadLetterURI = "mem://dl"
		require.NoError(t, cfg.Validate())
	})
}

// TestChatConfig_StawiRooms covers the Stawi room settings: always well formed,
// and in staging and production wired to real settlement, profile and queues.
func TestChatConfig_StawiRooms(t *testing.T) {
	t.Run("facts queue must have a valid scheme", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.QueueStawiFactsURI = "bogus://x"
		require.ErrorContains(t, cfg.Validate(), "QueueStawiFactsURI")
	})
	t.Run("reconcile interval must be positive", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.StawiReconcileIntervalSeconds = 0
		require.ErrorContains(t, cfg.Validate(), "StawiReconcileIntervalSeconds")
	})
	for _, env := range []string{"staging", "production", "prod"} {
		t.Run(env+" accepts a wired configuration", func(t *testing.T) {
			cfg := productionStawiConfig(env)
			require.NoError(t, cfg.Validate())
		})
		t.Run(env+" needs the settlement endpoint", func(t *testing.T) {
			cfg := productionStawiConfig(env)
			cfg.SettlementServiceURI = ""
			require.ErrorContains(t, cfg.Validate(), "SETTLEMENT_SERVICE_URI")
		})
		t.Run(env+" needs the profile endpoint", func(t *testing.T) {
			cfg := productionStawiConfig(env)
			cfg.ProfileServiceURI = ""
			require.ErrorContains(t, cfg.Validate(), "PROFILE_SERVICE_URI")
		})
		t.Run(env+" needs a durable facts subscription", func(t *testing.T) {
			cfg := productionStawiConfig(env)
			cfg.QueueStawiFactsURI = "mem://stawi.settlement.facts"
			require.ErrorContains(t, cfg.Validate(), "QUEUE_STAWI_FACTS_URI")
		})
		t.Run(env+" needs a durable drift queue", func(t *testing.T) {
			cfg := productionStawiConfig(env)
			cfg.QueueStawiDriftURI = "mem://chat.room.subscription_drift"
			require.ErrorContains(t, cfg.Validate(), "QUEUE_STAWI_DRIFT_URI")
		})
	}
	t.Run("production without Stawi rooms needs no settlement, facts or drift queue", func(t *testing.T) {
		cfg := productionStawiConfig("production")
		cfg.StawiRoomsEnabled = false
		cfg.SettlementServiceURI = ""
		cfg.QueueStawiFactsName = ""
		cfg.QueueStawiFactsURI = ""
		cfg.QueueStawiDriftURI = ""
		cfg.StawiReconcileIntervalSeconds = 0
		require.NoError(t, cfg.Validate())
	})
	t.Run("development may run on in-memory queues without settlement", func(t *testing.T) {
		cfg := validChatConfig()
		require.NoError(t, cfg.Validate())
	})
}

const (
	botOwnerA = "9bsv0s0hijjg02z5lbjg"
	botOwnerB = "9bsv0s0hijjg02qk7l1g"
)

func TestBotRoutesParse(t *testing.T) {
	t.Run("two routes", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.BotRoomRoutes = botOwnerA + "=nats://x:4222?jetstream=true&subject=a," + botOwnerB + "=nats://y"
		routes, err := cfg.BotRoutes()
		require.NoError(t, err)
		require.Len(t, routes, 2)
		require.Equal(t, "nats://x:4222?jetstream=true&subject=a", routes[botOwnerA])
		require.Equal(t, "nats://y", routes[botOwnerB])
		require.NoError(t, cfg.Validate())
	})
	t.Run("accepts a production profile id with letters past v", func(t *testing.T) {
		cfg := validChatConfig()
		cfg.BotRoomRoutes = "9bsv0s0hijjg02z5lbjg=nats://x"
		routes, err := cfg.BotRoutes()
		require.NoError(t, err)
		require.Contains(t, routes, "9bsv0s0hijjg02z5lbjg")
	})
	t.Run("empty", func(t *testing.T) {
		cfg := validChatConfig()
		routes, err := cfg.BotRoutes()
		require.NoError(t, err)
		require.Empty(t, routes)
	})
	for name, value := range map[string]string{
		"no separator":    botOwnerA,
		"empty uri":       botOwnerA + "=",
		"bad owner":       "NOTANOWNER=nats://x",
		"short owner":     "abc=nats://x",
		"bad scheme":      botOwnerA + "=bogus://x",
		"duplicate owner": botOwnerA + "=nats://x," + botOwnerA + "=nats://y",
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			cfg := validChatConfig()
			cfg.BotRoomRoutes = value
			_, err := cfg.BotRoutes()
			require.Error(t, err)
			require.Error(t, cfg.Validate())
		})
	}
}

func TestBotRoutesRefuseMemInProduction(t *testing.T) {
	cfg := productionStawiConfig("production")
	cfg.BotRoomRoutes = botOwnerA + "=mem://bot.room"
	require.ErrorContains(t, cfg.Validate(), "BOT_ROOM_ROUTES["+botOwnerA+"]")

	cfg.DoSetup = true
	require.NoError(t, cfg.Validate())

	durable := productionStawiConfig("production")
	durable.BotRoomRoutes = botOwnerA + "=nats://core-queue:4222?jetstream=true&subject=svc.chat.bot"
	require.NoError(t, durable.Validate())
}
