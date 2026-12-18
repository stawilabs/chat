package main

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/device/connectrpc/go/v2/device/v1/devicev1connect"
	"buf.build/gen/go/stawi/chat/connectrpc/go/v2/chat/v1/chatv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/otelconnect"
	"github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/cache/jetstreamkv"
	"github.com/pitabwire/frame/v3/cache/valkey"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	securityconnect "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/util"

	gtwconfig "github.com/stawilabs/chat/apps/gateway/config"
	"github.com/stawilabs/chat/apps/gateway/service/business"
	"github.com/stawilabs/chat/apps/gateway/service/handlers"
	"github.com/stawilabs/chat/apps/gateway/service/queues"
	"github.com/stawilabs/chat/pkg/connectserver"
)

//go:embed spec/chat.openapi.yaml
var chatAPISpecFile []byte

// gracefulShutdownTimeout bounds draining and shutting down the connection
// manager. It stays well below the 30s termination grace period, leaving room
// for the rest of the service to stop before the process is killed.
const gracefulShutdownTimeout = 15 * time.Second

func main() {
	ctx := context.Background()

	// Initialize configuration
	cfg, err := config.LoadWithOIDC[gtwconfig.GatewayConfig](ctx)
	if err != nil {
		util.Log(ctx).WithError(err).Error("could not process configs")
		return
	}

	// Validate configuration (fail-fast on invalid config)
	if err = cfg.Validate(); err != nil {
		util.Log(ctx).WithError(err).Error("invalid configuration")
		return
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "service_chat_gateway"
	}

	rawCache, err := setupCache(ctx, cfg)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not setup cache")
	}

	// Create service
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithConfig(&cfg),
		frame.WithCache(cfg.CacheName, rawCache),
	)
	defer svc.Stop(ctx)
	log := svc.Log(ctx)

	qManager := svc.QueueManager()

	// Setup chat service client
	chatServiceClient, err := setupChatServiceClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Fatal("main -- Could not setup chat service client")
	}

	// Setup device service client for delivery tracking
	deviceClient, err := setupDeviceClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Fatal("main -- Could not setup device service client")
	}

	// Setup connection manager with clients
	// Note: Outbound message delivery is handled by the default service via direct publish
	// The gateway focuses on inbound request processing and real-time features
	connectionManager := business.NewConnectionManager(
		ctx,
		chatServiceClient,
		deviceClient,
		rawCache,
		business.ConnectionManagerOptions{
			MaxConnectionsPerDevice: cfg.MaxConnectionsPerDevice,
			ConnectionTimeoutSec:    cfg.ConnectionTimeoutSec,
			HeartbeatIntervalSec:    cfg.HeartbeatIntervalSec,
			PoolExpectedDevices:     cfg.ConnectionPoolExpectedDevices,
			PoolMinSize:             cfg.ConnectionPoolMinSize,
			DispatchBufferSize:      cfg.DispatchBufferSize,
			DispatchTimeout:         time.Duration(cfg.DispatchTimeoutMs) * time.Millisecond,
			InboundRateLimit:        cfg.MaxEventsPerSecond,
			InboundRateBurst:        cfg.MaxEventBurst,
			ResumeRoomPageSize:      cfg.ResumeReplayRoomPageSize,
			ResumeHistoryPageSize:   cfg.ResumeReplayHistoryPageSize,
			ResumeMaxRooms:          cfg.ResumeReplayMaxRooms,
			ResumeMaxEvents:         cfg.ResumeReplayMaxEvents,
		},
	)
	// Graceful shutdown: drain connections and stop background tasks.
	// Defers run LIFO: connectionManager shuts down before svc.Stop. Once
	// draining is closed, every socket that ends is closed with Going Away.
	draining := make(chan struct{})
	defer func() {
		close(draining)
		drainCtx, drainCancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
		defer drainCancel()
		connectionManager.DrainConnections(drainCtx)
		if shutdownErr := connectionManager.Shutdown(drainCtx); shutdownErr != nil {
			util.Log(drainCtx).WithError(shutdownErr).Error("connection manager shutdown error")
		}
	}()

	offlineDeliveryQueuePublisher := frame.WithRegisterPublisher(
		cfg.QueueOfflineEventDeliveryName,
		cfg.QueueOfflineEventDeliveryURI,
	)

	shardQueueName := forShard(cfg.QueueGatewayEventDeliveryName, cfg.ShardID)
	shardQueueURI := forShard(cfg.QueueGatewayEventDeliveryURI, cfg.ShardID)

	gatewayEventQueueSubscriber := frame.WithRegisterSubscriber(
		shardQueueName, shardQueueURI,
		queues.NewGatewayEventsQueueHandler(&cfg, qManager, connectionManager),
	)

	// Setup gateway server
	gatewayHandler := setupGatewayServer(ctx, svc, chatServiceClient, connectionManager, draining)

	// Initialize the service with all options
	svc.Init(ctx, gatewayEventQueueSubscriber, offlineDeliveryQueuePublisher, frame.WithHTTPHandler(gatewayHandler))

	// Start the service
	err = svc.Run(ctx, "")
	if err != nil {
		log.WithError(err).Fatal("could not run Server")
	}
}

func setupCache(_ context.Context, cfg gtwconfig.GatewayConfig) (cache.RawCache, error) {
	cacheDSN := data.DSN(cfg.CacheURI)

	cacheOptions := []cache.Option{
		cache.WithDSN(cacheDSN),
	}

	if cfg.CacheCredentialsFile != "" {
		cacheOptions = append(cacheOptions, cache.WithCredsFile(cfg.CacheCredentialsFile))
	}

	switch {
	case cacheDSN.IsNats():
		// Setup cache for connection metadata
		return jetstreamkv.New(cacheOptions...)
	case cacheDSN.IsRedis():
		return valkey.New(cacheOptions...)
	default:
		return cache.NewInMemoryCache(), nil
	}
}

// setupChatServiceClient creates and configures the chat service client.
func setupChatServiceClient(
	ctx context.Context,
	cfg gtwconfig.GatewayConfig,
) (chatv1connect.ChatServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, common.ServiceTarget{
		Endpoint:              cfg.ChatServiceURI,
		WorkloadAPITargetPath: cfg.ChatServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceChatDrone,
	}, chatv1connect.NewChatServiceClient,
		// ChatService replies (history and replay pages) may exceed connect
		// v2's 4 MiB default read limit.
		common.WithConnectTransportOptions(connecthttp.WithReadMaxBytes(connectserver.ChatSendMaxBytes)),
	)
}

// setupDeviceClient creates and configures the device service client.
func setupDeviceClient(
	ctx context.Context,
	cfg gtwconfig.GatewayConfig,
) (devicev1connect.DeviceServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, common.ServiceTarget{
		Endpoint:              cfg.DeviceServiceURI,
		WorkloadAPITargetPath: cfg.DeviceServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceDevices,
	}, devicev1connect.NewDeviceServiceClient)
}

// setupGatewayServer initializes and configures the gateway server.
func setupGatewayServer(
	ctx context.Context,
	svc *frame.Service,
	chatServiceClient chatv1connect.ChatServiceClient,
	connectionManager business.ConnectionManager,
	draining <-chan struct{},
) http.Handler {
	securityMan := svc.SecurityManager()

	otelInterceptor, err := otelconnect.NewServerInterceptor()
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not configure open telemetry")
	}

	validateInterceptor := securityconnect.NewValidationInterceptor()

	authInterceptor := securityconnect.NewAuthInterceptor(securityMan.GetAuthenticator(ctx))

	gatewayServer := handlers.NewGatewayServer(svc, chatServiceClient, connectionManager)

	// The gateway's only tracer is this otelconnect interceptor (it does not
	// use frame's DefaultList). Tracing runs outermost so refused streams are
	// traced too; the error interceptor is last, closest to the handler.
	server := connect.NewServer(
		otelInterceptor, authInterceptor, validateInterceptor, connectserver.ErrorInterceptor(),
	)
	// GatewayServiceHandler: the Connect stream for real-time communication.
	chatv1connect.RegisterGatewayServiceHandler(server, gatewayServer)

	mux := http.NewServeMux()
	connectserver.Mount(mux, server, connectserver.Gateway())
	mux.Handle("/openapi.yaml", common.NewOpenAPIHandler(chatAPISpecFile, nil))

	// The app's stream arrives as a WebSocket: the public edge does not pass a
	// bidirectional HTTP stream.
	return connectserver.Socket(mux, connectserver.Gateway(), bearerAuthorizer(securityMan.GetAuthenticator(ctx)),
		connectserver.WithGoingAway(draining))
}

// forShard puts the shard number where template says %d. A queue URI also holds
// percent-encoded characters (stream_subjects=svc.chat.gateway.%3E), which a
// format function would rewrite.
func forShard(template string, shard int) string {
	return strings.ReplaceAll(template, "%d", strconv.Itoa(shard))
}

// bearerAuthorizer checks a request's access token.
func bearerAuthorizer(authenticator security.Authenticator) func(*http.Request) error {
	return func(r *http.Request) error {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			return errors.New("no bearer token")
		}
		_, err := authenticator.Authenticate(r.Context(), strings.TrimSpace(token))
		return err
	}
}
