//nolint:golines // Env-tagged config structs intentionally keep long single-line struct tags.
package config

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/pitabwire/frame/v3/config"
)

type ChatConfig struct {
	config.ConfigurationDefault

	DeviceServiceURI                         string `envDefault:"127.0.0.1:7020" env:"DEVICE_SERVICE_URI"`
	NotificationServiceURI                   string `envDefault:"127.0.0.1:7020" env:"NOTIFICATION_SERVICE_URI"`
	ProfileServiceURI                        string `envDefault:"127.0.0.1:7003" env:"PROFILE_SERVICE_URI"`
	TenancyServiceURI                        string `envDefault:"127.0.0.1:7003" env:"TENANCY_SERVICE_URI"`
	DeviceServiceWorkloadAPITargetPath       string `envDefault:"/ns/profile/sa/service-devices" env:"DEVICE_SERVICE_WORKLOAD_API_TARGET_PATH"`
	NotificationServiceWorkloadAPITargetPath string `envDefault:"/ns/notifications/sa/service-notification" env:"NOTIFICATION_SERVICE_WORKLOAD_API_TARGET_PATH"`
	ProfileServiceWorkloadAPITargetPath      string `envDefault:"/ns/profile/sa/service-profile" env:"PROFILE_SERVICE_WORKLOAD_API_TARGET_PATH"`
	TenancyServiceWorkloadAPITargetPath      string `envDefault:"/ns/auth/sa/service-tenancy" env:"TENANCY_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// StawiRoomsEnabled turns Stawi rooms on. Off, chat is a messenger only: no
	// settlement client, no facts subscription, no reconciler, and room acts are
	// refused as unavailable.
	StawiRoomsEnabled bool `envDefault:"true" env:"STAWI_ROOMS_ENABLED"`

	// Settlement is Stawi's one chain writer: chat relays room acts to its
	// RoomService. Empty disables Stawi room acts (development).
	SettlementServiceURI                   string `envDefault:"" env:"SETTLEMENT_SERVICE_URI"`
	SettlementServiceWorkloadAPITargetPath string `envDefault:"/ns/stawi/sa/service-settlement" env:"SETTLEMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Settlement's chain facts (finance.v1 events on svc.stawi.settlement.events)
	// that chat's chain consumer applies to Stawi rooms.
	QueueStawiFactsName string `envDefault:"stawi.settlement.facts"       env:"QUEUE_STAWI_FACTS_NAME"`
	QueueStawiFactsURI  string `envDefault:"mem://stawi.settlement.facts" env:"QUEUE_STAWI_FACTS_URI"`
	// room.subscription_drift reports from the reconciler; an empty name disables publishing.
	QueueStawiDriftName           string `envDefault:"chat.room.subscription_drift"       env:"QUEUE_STAWI_DRIFT_NAME"`
	QueueStawiDriftURI            string `envDefault:"mem://chat.room.subscription_drift" env:"QUEUE_STAWI_DRIFT_URI"`
	StawiReconcileIntervalSeconds int    `envDefault:"300"                                env:"STAWI_RECONCILE_INTERVAL_SECONDS"`

	// SystemAccessID must be supplied per-environment via STATIC_SYSTEM_ACCESS_ID.
	// No default is baked in: a hardcoded, source-visible system access identifier
	// would be a predictable, attacker-guessable privileged principal if shipped.
	SystemAccessID string `env:"STATIC_SYSTEM_ACCESS_ID"`

	// GatewayServiceNames are the service_name claims of the gateway's service
	// account. Only an internal principal carrying one of these may act on
	// behalf of a user it names (Live sources, device replay lookups).
	GatewayServiceNames []string `envDefault:"service_chat_gateway" env:"GATEWAY_SERVICE_NAMES" envSeparator:","`

	QueueDeviceEventDeliveryName string `envDefault:"device.event.delivery"       env:"QUEUE_DEVICE_EVENT_DELIVERY_NAME"`
	QueueDeviceEventDeliveryURI  string `envDefault:"mem://device.event.delivery" env:"QUEUE_DEVICE_EVENT_DELIVERY_URI"`

	QueueOfflineEventDeliveryName string `envDefault:"offline.event.delivery"              env:"QUEUE_OFFLINE_EVENT_DELIVERY_NAME"`
	QueueOfflineEventDeliveryURI  string `envDefault:"mem://offline.device.event.delivery" env:"QUEUE_OFFLINE_EVENT_DELIVERY_URI"`

	QueueGatewayEventDeliveryName string   `envDefault:"gateway.event.delivery.%d"                env:"QUEUE_GATEWAY_EVENT_DELIVERY_NAME"`
	QueueGatewayEventDeliveryURI  []string `envDefault:"mem://gateway.event.delivery.0" env:"QUEUE_GATEWAY_EVENT_DELIVERY_URI"`

	ShardCount int `envDefault:"1" env:"SHARD_COUNT"`

	// Durable room-fact stream (chat.room.event.published). Published only for
	// rooms whose metadata carries the group key; an empty name disables it.
	QueueRoomEventPublishedName string `envDefault:"chat.room.event.published"       env:"QUEUE_ROOM_EVENT_PUBLISHED_NAME"`
	QueueRoomEventPublishedURI  string `envDefault:"mem://chat.room.event.published" env:"QUEUE_ROOM_EVENT_PUBLISHED_URI"`

	// BotRoomRoutes forwards what people send in a bot's room to a queue the bot
	// owns: comma-separated "<owner profile id>=<queue uri>". The queue name is
	// "bot.room.<owner>". Empty routes nothing.
	BotRoomRoutes string `envDefault:"" env:"BOT_ROOM_ROUTES"`

	// Dead-letter queue for deliveries that exceed max retries
	QueueDeadLetterName          string `envDefault:"dead.letter.queue"       env:"QUEUE_DEAD_LETTER_NAME"`
	QueueDeadLetterURI           string `envDefault:"mem://dead.letter.queue" env:"QUEUE_DEAD_LETTER_URI"`
	MaxDeliveryRetries           int    `envDefault:"5"                       env:"MAX_DELIVERY_RETRIES"`
	DeviceSearchPageSize         int    `envDefault:"100"                     env:"DEVICE_SEARCH_PAGE_SIZE"`
	ProfileDeviceCacheTTLSeconds int    `envDefault:"5" env:"PROFILE_DEVICE_CACHE_TTL_SECONDS"`

	// Device service circuit breaker: after DeviceCBMaxFailures consecutive
	// availability failures, device calls fail fast for DeviceCBResetTimeoutSeconds,
	// then up to DeviceCBHalfOpenMaxRequests trial calls decide whether it closes.
	// A value of 0 or less takes the breaker default (5, 30s, 3).
	DeviceCBMaxFailures            int `envDefault:"5"  env:"DEVICE_CB_MAX_FAILURES"`
	DeviceCBResetTimeoutSeconds    int `envDefault:"30" env:"DEVICE_CB_RESET_TIMEOUT_SECONDS"`
	DeviceCBHalfOpenMaxRequests    int `envDefault:"3"  env:"DEVICE_CB_HALF_OPEN_MAX_REQUESTS"`
	ProfileDeviceCacheMaxEntries   int `envDefault:"512" env:"PROFILE_DEVICE_CACHE_MAX_ENTRIES"`
	DeviceReplayMaxEventsPerDevice int `envDefault:"1000" env:"DEVICE_REPLAY_MAX_EVENTS_PER_DEVICE"`
	DeviceReplayRetentionHours     int `envDefault:"168" env:"DEVICE_REPLAY_RETENTION_HOURS"`
	CallDirectMaxParticipants      int `envDefault:"2" env:"CALL_DIRECT_MAX_PARTICIPANTS"`
	CallMeshMaxParticipants        int `envDefault:"6" env:"CALL_MESH_MAX_PARTICIPANTS"`
	CallMaxVideoPublishers         int `envDefault:"5" env:"CALL_MAX_VIDEO_PUBLISHERS"`
}

// Validate checks that the configuration is valid.
// Returns an error if any validation fails.
func (c *ChatConfig) Validate() error {
	var errs []error

	errs = append(errs, c.validateShardConfig()...)
	errs = append(errs, c.validateQueueURIs()...)
	errs = append(errs, c.validatePositiveLimits()...)
	errs = append(errs, c.validateCallLimits()...)
	errs = append(errs, c.validateStawiRooms()...)
	errs = append(errs, c.validateDeployedQueues()...)
	errs = append(errs, c.validateBotRoutes()...)

	return errors.Join(errs...)
}

// validateDeployedQueues refuses in-memory queues in staging and production:
// a mem:// queue is private to one replica and lost on restart, so deliveries
// (and outbox rows the relay already marked dispatched) would silently vanish.
// The Stawi queues are checked with the rest of the Stawi settings.
func (c *ChatConfig) validateDeployedQueues() []error {
	if !c.isDeployed() || c.inSetup() {
		return nil
	}
	queues := map[string]string{
		"QUEUE_DEVICE_EVENT_DELIVERY_URI":  c.QueueDeviceEventDeliveryURI,
		"QUEUE_OFFLINE_EVENT_DELIVERY_URI": c.QueueOfflineEventDeliveryURI,
		"QUEUE_DEAD_LETTER_URI":            c.QueueDeadLetterURI,
		"EVENTS_QUEUE_URL (publish)":       c.GetEventsQueuePublishURL(),
		"EVENTS_QUEUE_URL (subscribe)":     c.GetEventsQueueSubscribeURL(),
	}
	if c.QueueRoomEventPublishedName != "" {
		queues["QUEUE_ROOM_EVENT_PUBLISHED_URI"] = c.QueueRoomEventPublishedURI
	}
	for i, uri := range c.QueueGatewayEventDeliveryURI {
		queues[fmt.Sprintf("QUEUE_GATEWAY_EVENT_DELIVERY_URI[%d]", i)] = uri
	}
	return refuseInMemory(queues)
}

// refuseInMemory reports each named URI that is in-memory, in name order.
func refuseInMemory(uris map[string]string) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(uris)) {
		if strings.HasPrefix(uris[name], "mem://") {
			errs = append(errs, fmt.Errorf("%s must be durable in staging and production, not mem://", name))
		}
	}
	return errs
}

func (c *ChatConfig) validateShardConfig() []error {
	var errs []error
	if c.ShardCount <= 0 {
		errs = append(errs, errors.New("ShardCount must be > 0"))
	}
	if len(c.QueueGatewayEventDeliveryURI) != c.ShardCount && !c.inSetup() {
		errs = append(errs, fmt.Errorf("QueueGatewayEventDeliveryURI count (%d) must match ShardCount (%d)",
			len(c.QueueGatewayEventDeliveryURI), c.ShardCount))
	}
	return errs
}

func (c *ChatConfig) validateQueueURIs() []error {
	var errs []error
	if err := validateQueueURI(c.QueueDeviceEventDeliveryURI, "QueueDeviceEventDeliveryURI"); err != nil {
		errs = append(errs, err)
	}
	if err := validateQueueURI(c.QueueOfflineEventDeliveryURI, "QueueOfflineEventDeliveryURI"); err != nil {
		errs = append(errs, err)
	}
	if c.QueueRoomEventPublishedName != "" {
		if err := validateQueueURI(c.QueueRoomEventPublishedURI, "QueueRoomEventPublishedURI"); err != nil {
			errs = append(errs, err)
		}
	}
	for i, uri := range c.QueueGatewayEventDeliveryURI {
		if err := validateQueueURI(uri, fmt.Sprintf("QueueGatewayEventDeliveryURI[%d]", i)); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func (c *ChatConfig) validatePositiveLimits() []error {
	var errs []error
	errs = append(errs, validatePositiveInt(c.MaxDeliveryRetries, "MaxDeliveryRetries"))
	errs = append(errs, validatePositiveInt(c.DeviceSearchPageSize, "DeviceSearchPageSize"))
	errs = append(errs, validatePositiveInt(c.ProfileDeviceCacheTTLSeconds, "ProfileDeviceCacheTTLSeconds"))
	errs = append(errs, validatePositiveInt(c.ProfileDeviceCacheMaxEntries, "ProfileDeviceCacheMaxEntries"))
	errs = append(errs, validatePositiveInt(c.DeviceReplayMaxEventsPerDevice, "DeviceReplayMaxEventsPerDevice"))
	errs = append(errs, validatePositiveInt(c.DeviceReplayRetentionHours, "DeviceReplayRetentionHours"))
	return errs
}

func (c *ChatConfig) validateCallLimits() []error {
	var errs []error
	errs = append(errs, validatePositiveInt(c.CallDirectMaxParticipants, "CallDirectMaxParticipants"))
	errs = append(errs, validatePositiveInt(c.CallMeshMaxParticipants, "CallMeshMaxParticipants"))
	errs = append(errs, validatePositiveInt(c.CallMaxVideoPublishers, "CallMaxVideoPublishers"))
	if c.CallMeshMaxParticipants < c.CallDirectMaxParticipants {
		errs = append(errs, errors.New("CallMeshMaxParticipants must be >= CallDirectMaxParticipants"))
	}
	if c.CallMaxVideoPublishers > c.CallMeshMaxParticipants {
		errs = append(errs, errors.New("CallMaxVideoPublishers must be <= CallMeshMaxParticipants"))
	}
	return errs
}

// isDeployed reports whether the service runs in a shared environment, where
// Stawi rooms must be wired to real settlement, profile and queues.
// inSetup reports a setup process (the migration and permissions Jobs: argv
// "setup ...", DO_SETUP, or the older "migrate"/DO_MIGRATION), which serves no
// traffic and so is not held to the serving queues. DoDatabaseMigrate alone
// misses argv "setup migrate", the deployed Job's arguments.
func (c *ChatConfig) inSetup() bool {
	return c.IsSetupMode() || c.DoDatabaseMigrate()
}

func (c *ChatConfig) isDeployed() bool {
	switch strings.ToLower(c.Environment()) {
	case "staging", "production", "prod":
		return true
	default:
		return false
	}
}

func (c *ChatConfig) validateStawiRooms() []error {
	if !c.StawiRoomsEnabled {
		return nil
	}
	var errs []error
	if c.QueueStawiFactsName == "" {
		errs = append(errs, errors.New("QueueStawiFactsName cannot be empty"))
	}
	if err := validateQueueURI(c.QueueStawiFactsURI, "QueueStawiFactsURI"); err != nil {
		errs = append(errs, err)
	}
	if c.QueueStawiDriftName != "" {
		if err := validateQueueURI(c.QueueStawiDriftURI, "QueueStawiDriftURI"); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, validatePositiveInt(c.StawiReconcileIntervalSeconds, "StawiReconcileIntervalSeconds"))
	if !c.isDeployed() || c.inSetup() {
		return errs
	}
	if c.SettlementServiceURI == "" {
		errs = append(errs, errors.New("SETTLEMENT_SERVICE_URI is required in staging and production"))
	}
	if c.ProfileServiceURI == "" {
		errs = append(errs, errors.New("PROFILE_SERVICE_URI is required in staging and production: "+
			"chain addresses resolve to profiles through it"))
	}
	if strings.HasPrefix(c.QueueStawiFactsURI, "mem://") {
		errs = append(errs, errors.New("QUEUE_STAWI_FACTS_URI must be a durable subscription to settlement's "+
			"facts in staging and production, not mem://"))
	}
	if c.QueueStawiDriftName != "" && strings.HasPrefix(c.QueueStawiDriftURI, "mem://") {
		errs = append(errs, errors.New("QUEUE_STAWI_DRIFT_URI must be durable in staging and production, not mem://"))
	}
	return errs
}

func validatePositiveInt(value int, name string) error {
	if value > 0 {
		return nil
	}
	return fmt.Errorf("%s must be > 0", name)
}

// validateQueueURI checks that a queue URI has a valid scheme.
func validateQueueURI(uri, name string) error {
	if uri == "" {
		return fmt.Errorf("%s cannot be empty", name)
	}

	validSchemes := []string{"mem://", "redis://", "amqp://", "nats://", "kafka://"}
	for _, scheme := range validSchemes {
		if strings.HasPrefix(uri, scheme) {
			return nil
		}
	}

	// Never echo the URI: it can carry credentials.
	return fmt.Errorf("%s has invalid scheme %s (must be one of: %s)",
		name, describeScheme(uri), strings.Join(validSchemes, ", "))
}

// describeScheme names the scheme of a URI without any other part of it.
func describeScheme(uri string) string {
	scheme, _, found := strings.Cut(uri, "://")
	if !found || scheme == "" || len(scheme) > 16 || strings.ContainsAny(scheme, "@/:? ") {
		return "(none)"
	}
	return scheme + "://"
}

// botOwnerPattern is a profile id (xid) as it appears in a bot room key.
var botOwnerPattern = regexp.MustCompile(`^[0-9a-z]{20}$`)

// BotRoutes parses BotRoomRoutes into owner profile id -> queue URI. Each entry
// is split on its first "=", since a URI may carry its own.
func (c *ChatConfig) BotRoutes() (map[string]string, error) {
	routes := map[string]string{}
	if strings.TrimSpace(c.BotRoomRoutes) == "" {
		return routes, nil
	}
	for entry := range strings.SplitSeq(c.BotRoomRoutes, ",") {
		owner, uri, ok := strings.Cut(strings.TrimSpace(entry), "=")
		owner, uri = strings.TrimSpace(owner), strings.TrimSpace(uri)
		if !ok || owner == "" || uri == "" {
			return nil, errors.New("BOT_ROOM_ROUTES entries must be <owner profile id>=<queue uri>")
		}
		if !botOwnerPattern.MatchString(owner) {
			return nil, fmt.Errorf("BOT_ROOM_ROUTES owner %q is not a profile id", owner)
		}
		if _, dup := routes[owner]; dup {
			return nil, fmt.Errorf("BOT_ROOM_ROUTES[%s] is listed twice", owner)
		}
		if err := validateQueueURI(uri, "BOT_ROOM_ROUTES["+owner+"]"); err != nil {
			return nil, err
		}
		routes[owner] = uri
	}
	return routes, nil
}

func (c *ChatConfig) validateBotRoutes() []error {
	routes, err := c.BotRoutes()
	if err != nil {
		return []error{err}
	}
	if !c.isDeployed() || c.inSetup() {
		return nil
	}
	queues := map[string]string{}
	for owner, uri := range routes {
		queues["BOT_ROOM_ROUTES["+owner+"]"] = uri
	}
	return refuseInMemory(queues)
}
