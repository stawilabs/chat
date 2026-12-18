package main

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"buf.build/gen/go/antinvestor/device/connectrpc/go/v2/device/v1/devicev1connect"
	"buf.build/gen/go/antinvestor/notification/connectrpc/go/v2/notification/v1/notificationv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/stawi/chat/connectrpc/go/v2/chat/v1/chatv1connect"
	chatpb "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"buf.build/gen/go/stawi/finance/connectrpc/go/v2/settlement/v1/settlementv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/antinvestor/common/v3/servicecatalog"
	"github.com/antinvestor/service-profile/client/accounts"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security/authorizer"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/reflect/protoreflect"

	aconfig "github.com/stawilabs/chat/apps/default/config"
	"github.com/stawilabs/chat/apps/default/service/authz"
	"github.com/stawilabs/chat/apps/default/service/business"
	"github.com/stawilabs/chat/apps/default/service/events"
	"github.com/stawilabs/chat/apps/default/service/handlers"
	"github.com/stawilabs/chat/apps/default/service/health"
	"github.com/stawilabs/chat/apps/default/service/queues"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/service/stawi"
	"github.com/stawilabs/chat/apps/default/service/stawi/settlement"
	"github.com/stawilabs/chat/pkg/connectserver"
)

//go:embed spec/chat.openapi.yaml
var chatAPISpecFile []byte

// runService initializes and starts the chat service with all dependencies.
func runService(ctx context.Context) error {
	// Initialize configuration
	cfg, err := config.LoadWithOIDC[aconfig.ChatConfig](ctx)
	if err != nil {
		util.Log(ctx).WithError(err).Error("could not process configs")
		return err
	}

	// Validate the serving configuration (fail-fast on invalid config). The
	// setup Job carries only what setup needs (database, tenancy), not the
	// queues and upstreams the server validates, so setup skips it.
	if !frame.ShouldRunSetup(&cfg) {
		if err = cfg.Validate(); err != nil {
			util.Log(ctx).WithError(err).Error("invalid configuration")
			return err
		}
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "service_chat"
	}

	// Create service
	ctx, svc := frame.NewServiceWithContext(
		ctx,
		frame.WithConfig(&cfg),
		frame.WithDatastore(),
	)
	defer svc.Stop(ctx)
	log := svc.Log(ctx)

	sm := svc.SecurityManager()

	// Get publisher for event handlers
	workMan := svc.WorkManager()
	eventsMan := svc.EventsManager()
	queueMan := svc.QueueManager()

	dbManager := svc.DatastoreManager()
	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)

	// Readiness reflects real DB connectivity, so a pod with a dead pool is
	// pulled from rotation instead of black-holing traffic.
	svc.AddHealthCheck(health.DBChecker{Pool: dbPool})

	// Setup mode (argv "setup", DO_SETUP, or legacy argv "migrate" /
	// DO_MIGRATION) runs the one-shot setup plan and exits: SQL migrations,
	// then ChatService's permission manifest published to tenancy. It runs
	// before the outbound service clients are built: they need a resolved
	// OIDC token endpoint and setup uses none of them.
	if frame.ShouldRunSetup(&cfg) {
		return runSetup(ctx, svc, &cfg)
	}

	// Setup clients and services (runtime path only)
	deviceCli, err := setupDeviceClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Fatal("main -- Could not setup device client")
	}
	// Delivery workers reach the device service through a circuit breaker, so
	// an outage fails fast into the retry/backoff path instead of every worker
	// waiting out its own timeout.
	deviceCli = queues.NewBreakingDeviceClient(ctx, deviceCli, &cfg)

	notificationCli, err := setupNotificationClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Fatal("main -- Could not setup notification client")
	}

	profileCli, err := setupProfileClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Fatal("main -- Could not setup profile client")
	}

	// Setup Keto authorization service
	auth := sm.GetAuthorizer(ctx)
	authzMiddleware := authz.NewMiddleware(auth)

	stawiChain, stawiServerOpts := setupStawi(ctx, &cfg, dbPool, workMan, queueMan, profileCli, authzMiddleware)
	connectHandler := setupConnectServer(ctx, svc, notificationCli, profileCli, authzMiddleware, stawiServerOpts...)
	dlp := queues.NewDeadLetterPublisher(&cfg, queueMan)
	deadLetterRepo := repository.NewDeadLetterRepository(ctx, dbPool, workMan)

	serviceOptions := []frame.Option{
		frame.WithHTTPHandler(connectHandler),
		frame.WithRegisterPublisher(cfg.QueueDeadLetterName, cfg.QueueDeadLetterURI),
		frame.WithRegisterPublisher(cfg.QueueRoomEventPublishedName, cfg.QueueRoomEventPublishedURI),
		frame.WithRegisterSubscriber(
			cfg.QueueDeadLetterName, cfg.QueueDeadLetterURI,
			queues.NewDeadLetterConsumer(&cfg, deadLetterRepo),
		),
		frame.WithRegisterPublisher(cfg.QueueDeviceEventDeliveryName, cfg.QueueDeviceEventDeliveryURI),
		frame.WithRegisterSubscriber(
			cfg.QueueDeviceEventDeliveryName, cfg.QueueDeviceEventDeliveryURI,
			queues.NewHotPathDeliveryQueueHandler(&cfg, queueMan, workMan, dbPool, deviceCli, dlp),
		),
		frame.WithRegisterPublisher(cfg.QueueOfflineEventDeliveryName, cfg.QueueOfflineEventDeliveryURI),
		frame.WithRegisterSubscriber(
			cfg.QueueOfflineEventDeliveryName, cfg.QueueOfflineEventDeliveryURI,
			queues.NewOfflineDeliveryQueueHandler(&cfg, queueMan, deviceCli, dlp),
		),
	}

	serviceOptions = append(serviceOptions, gatewayPublisherOptions(cfg)...)
	relayOpts, err := outboxRelayOptions(ctx, &cfg, dbPool, workMan, queueMan, eventsMan,
		stawiLoop(cfg, stawiChain))
	if err != nil {
		return err
	}
	serviceOptions = append(serviceOptions, relayOpts...)
	serviceOptions = append(serviceOptions, stawiOptions(cfg, stawiChain)...)

	serviceOptions = append(serviceOptions,
		eventHandlerOption(ctx, &cfg, dbPool, workMan, queueMan, eventsMan, authzMiddleware))

	// Initialize the service with all options
	svc.Init(ctx, serviceOptions...)

	return svc.Run(ctx, "")
}

func main() {
	ctx := context.Background()
	if err := runService(ctx); err != nil {
		util.Log(ctx).WithError(err).Fatal("could not run service")
	}
}

// gatewayPublisherOptions builds one publisher option per gateway delivery shard.
func gatewayPublisherOptions(cfg aconfig.ChatConfig) []frame.Option {
	opts := make([]frame.Option, 0, cfg.ShardCount)
	for i := range cfg.ShardCount {
		opts = append(opts, frame.WithRegisterPublisher(
			fmt.Sprintf(cfg.QueueGatewayEventDeliveryName, i),
			cfg.QueueGatewayEventDeliveryURI[i],
		))
	}
	return opts
}

// eventHandlerOption registers the room event handlers.
func eventHandlerOption(
	ctx context.Context,
	cfg *aconfig.ChatConfig,
	dbPool pool.Pool,
	workMan workerpool.Manager,
	queueMan queue.Manager,
	eventsMan frevents.Manager,
	authzMiddleware authz.Middleware,
) frame.Option {
	return frame.WithRegisterEvents(
		events.NewRoomCreatedQueue(ctx, eventsMan),
		events.NewSubscriptionAddQueue(ctx, dbPool, workMan, eventsMan),
		events.NewSubscriptionAuthorizeQueue(ctx, dbPool, workMan, eventsMan, authzMiddleware),
		events.NewRoomOutboxLoggingQueue(ctx, dbPool, workMan, eventsMan),
		events.NewFanoutEventHandler(ctx, cfg, dbPool, workMan, queueMan, eventsMan),
	)
}

// outboxRelayOptions builds the frame background-consumer option that runs the
// transactional-outbox relay (sole publisher draining room_outbox) for the
// lifetime of the service. The relay also publishes the durable
// chat.room.event.published fact for rooms that opted in through room
// metadata, so the fact stream shares the relay's ordering and delivery
// guarantees instead of introducing a second publisher.
//
// Bot-room routes are not registered as required publishers: a route that is
// unreachable must not stop chat from starting. The fact publisher opens each
// route on first use (named events.BotRoomQueueName(owner)) and retries on a
// later pass, and a second background consumer publishes bot-room messages so
// a slow route never delays ordinary delivery. A malformed BOT_ROOM_ROUTES
// still refuses to start.
func outboxRelayOptions(
	ctx context.Context,
	cfg *aconfig.ChatConfig,
	dbPool pool.Pool,
	workMan workerpool.Manager,
	queueMan queue.Manager,
	eventsMan frevents.Manager,
	extraLoops ...func(context.Context) error,
) ([]frame.Option, error) {
	botRoutes, err := cfg.BotRoutes()
	if err != nil {
		return nil, err
	}
	outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)
	factPublisher := events.NewRoomEventFactPublisher(
		repository.NewRoomRepository(ctx, dbPool, workMan),
		repository.NewRoomEventRepository(ctx, dbPool, workMan),
		queueMan,
		cfg.QueueRoomEventPublishedName,
		botRoutes,
	)
	// The relay is the sole publisher draining room_outbox, run as a frame
	// background consumer so its lifecycle is owned by the service.
	relay := events.NewOutboxRelay(outboxRepo, eventsMan, factPublisher)
	loops := []func(context.Context) error{relay.Run}
	if botRelay := relay.BotRelay(); botRelay != nil {
		loops = append(loops, botRelay.Run)
	}
	// Frame keeps ONE background consumer: each WithBackgroundConsumer replaces
	// the one before it. Everything that loops in the background, here and in
	// extraLoops (the Stawi reconciler), therefore runs under this one.
	loops = append(
		loops,
		slices.DeleteFunc(extraLoops, func(f func(context.Context) error) bool { return f == nil })...)
	opts := []frame.Option{frame.WithBackgroundConsumer(runTogether(loops...))}
	for _, owner := range slices.Sorted(maps.Keys(botRoutes)) {
		util.Log(ctx).WithFields(map[string]any{"owner": owner, "queue": events.BotRoomQueueName(owner)}).
			Info("bot room route configured")
	}
	return opts, nil
}

// runTogether runs every loop concurrently under one context and returns once
// all of them have returned. If one returns an error the others are cancelled
// and waited for, and that first error is returned; Frame then stops the
// service, so a failed loop is never left silently missing next to a running
// one. A loop that returns nil on its own leaves the others running.
func runTogether(loops ...func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		group, groupCtx := errgroup.WithContext(ctx)
		for _, loop := range loops {
			group.Go(func() error { return loop(groupCtx) })
		}
		return group.Wait()
	}
}

// chatServiceDescriptor is the service whose permission manifest chat owns
// (namespace service_chat).
func chatServiceDescriptor() protoreflect.ServiceDescriptor {
	return chatpb.File_chat_v1_chat_proto.Services().ByName("ChatService")
}

// setupOptions registers chat's setup plan: the migrate step and, when
// PERMISSIONS_REGISTRATION_URL is set, the permissions step that publishes
// ChatService's manifest (namespace service_chat) to tenancy. Both steps are
// idempotent: applied migrations are skipped and tenancy accepts an unchanged
// manifest as a no-op.
func setupOptions(cfg *aconfig.ChatConfig) []frame.Option {
	return []frame.Option{
		frame.WithSetupTask(frame.SetupTaskMigrate, func(ctx context.Context, s *frame.Service) error {
			return migrate(ctx, s.DatastoreManager(), cfg.GetDatabaseMigrationPath())
		}),
		frame.WithPermissionRegistration(chatServiceDescriptor()),
	}
}

// runSetup runs the setup plan for this process and exits; it never serves.
func runSetup(ctx context.Context, svc *frame.Service, cfg *aconfig.ChatConfig) error {
	svc.Init(ctx, setupOptions(cfg)...)
	util.Log(ctx).WithField("steps", svc.SetupTaskNames()).Info("main -- running setup plan")
	if err := svc.RunSetupForProcess(ctx, cfg); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	util.Log(ctx).Info("main -- setup complete; exiting")
	return nil
}

// migrate applies the SQL migrations under migrationPath.
func migrate(ctx context.Context, dbManager datastore.Manager, migrationPath string) error {
	// Frame's migration scanner stores basenames, then SaveMigrationString
	// does os.Stat(basename). When WORKDIR is "/" (container default) the
	// file is not found, so frame prefixes names with "string:" and treats
	// every migration as new — re-applying SQL that already ran. Chdir into
	// the migrations directory so basename lookups succeed.
	if abs, err := filepath.Abs(migrationPath); err == nil {
		if chdirErr := os.Chdir(abs); chdirErr != nil {
			util.Log(ctx).WithError(chdirErr).WithField("path", abs).
				Warn("main -- could not chdir to migration path; string: migration duplicates may appear")
		} else {
			migrationPath = "."
		}
	}
	return repository.Migrate(ctx, dbManager, migrationPath)
}

// stawiLoop is the reconciler, run on its interval; it is nil with Stawi rooms
// off. It runs in the same background consumer as the outbox relays.
func stawiLoop(cfg aconfig.ChatConfig, chain *business.StawiChain) func(context.Context) error {
	if !cfg.StawiRoomsEnabled {
		return nil
	}
	return func(ctx context.Context) error {
		return chain.Run(ctx, time.Duration(cfg.StawiReconcileIntervalSeconds)*time.Second)
	}
}

// stawiOptions subscribes the chain consumer to settlement's facts and
// registers the drift publisher.
// With Stawi rooms off there is nothing to consume, reconcile or publish.
func stawiOptions(cfg aconfig.ChatConfig, chain *business.StawiChain) []frame.Option {
	if !cfg.StawiRoomsEnabled {
		return nil
	}
	opts := []frame.Option{
		frame.WithRegisterSubscriber(
			cfg.QueueStawiFactsName,
			cfg.QueueStawiFactsURI,
			queues.NewStawiFactsHandler(chain),
		),
	}
	if cfg.QueueStawiDriftName != "" {
		opts = append(opts, frame.WithRegisterPublisher(cfg.QueueStawiDriftName, cfg.QueueStawiDriftURI))
	}
	return opts
}

// setupSettlement connects to settlement's RoomService and AccountService as
// chat's service principal (workload identity, OAuth2 and retries from cfg).
// An empty endpoint is a development posture: Stawi room acts and DM partner
// account and contact guardian key lookups are then refused as unavailable,
// while bound rooms stay guarded and facts are applied.
func setupSettlement(
	ctx context.Context, cfg aconfig.ChatConfig,
) (stawi.Rooms, stawi.ProfileAccounts, stawi.GuardianKeys, error) {
	if !cfg.StawiRoomsEnabled {
		util.Log(ctx).Info("main -- Stawi rooms are off (STAWI_ROOMS_ENABLED=false); room acts are refused")
		return nil, nil, nil, nil
	}
	if cfg.SettlementServiceURI == "" {
		util.Log(ctx).Warn("main -- no settlement endpoint; Stawi room acts are refused")
		return nil, nil, nil, nil
	}
	target := common.ServiceTarget{
		Endpoint:              cfg.SettlementServiceURI,
		WorkloadAPITargetPath: cfg.SettlementServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceStawiSettlement,
	}
	roomsCli, err := connection.NewServiceClient(ctx, &cfg, target, settlementv1connect.NewRoomServiceClient)
	if err != nil {
		return nil, nil, nil, err
	}
	accountsCli, err := connection.NewServiceClient(ctx, &cfg, target, settlementv1connect.NewAccountServiceClient)
	if err != nil {
		return nil, nil, nil, err
	}
	return settlement.NewRooms(roomsCli), settlement.NewProfileAccounts(accountsCli),
		settlement.NewGuardianKeys(accountsCli), nil
}

// setupStawi wires Stawi rooms: settlement relays room acts and answers DM
// partner accounts, profile maps chain addresses to profiles (client/accounts
// over the profile client), and the chain consumer applies settlement's facts.
func setupStawi(
	ctx context.Context,
	cfg *aconfig.ChatConfig,
	dbPool pool.Pool,
	workMan workerpool.Manager,
	queueMan queue.Manager,
	profileCli profilev1connect.ProfileServiceClient,
	authzMiddleware authz.Middleware,
) (*business.StawiChain, []handlers.ServerOption) {
	rooms, profileAccounts, guardianKeys, err := setupSettlement(ctx, *cfg)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("main -- could not set up the settlement client")
	}
	accountResolver := accounts.New(profileCli)
	chain := newStawiChain(ctx, dbPool, workMan, queueMan, cfg, rooms, accountResolver, authzMiddleware)
	return chain, []handlers.ServerOption{
		handlers.WithStawi(rooms, accountResolver),
		handlers.WithProfileAccounts(profileAccounts),
		handlers.WithGuardianKeys(guardianKeys),
	}
}

// newStawiChain builds the chain consumer that applies settlement's facts.
func newStawiChain(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
	queueMan queue.Manager,
	cfg *aconfig.ChatConfig,
	rooms stawi.Rooms,
	accountResolver stawi.AccountResolver,
	authzMiddleware authz.Middleware,
) *business.StawiChain {
	return business.NewStawiChain(business.StawiChainDeps{
		Pool:     dbPool,
		RoomRepo: repository.NewRoomRepository(ctx, dbPool, workMan),
		SubRepo:  repository.NewRoomSubscriptionRepository(ctx, dbPool, workMan),
		Bindings: repository.NewStawiRoomRepository(ctx, dbPool, workMan),
		Calls:    repository.NewStawiRoomCallRepository(ctx, dbPool, workMan),
		Store:    repository.NewStawiChainStore(dbPool),
		Accounts: accountResolver,
		Rooms:    rooms,
		Authz:    authzMiddleware,
		Drift:    queues.NewStawiDriftPublisher(queueMan, cfg.QueueStawiDriftName),
		// Refused activations are kept with the dead letters for an operator.
		DeadLetters: repository.NewDeadLetterRepository(ctx, dbPool, workMan),
	})
}

// setupNotificationClient creates and configures the notification client.
func setupNotificationClient(
	ctx context.Context,
	cfg aconfig.ChatConfig) (notificationv1connect.NotificationServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, common.ServiceTarget{
		Endpoint:              cfg.NotificationServiceURI,
		WorkloadAPITargetPath: cfg.NotificationServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceNotification,
	}, notificationv1connect.NewNotificationServiceClient)
}

// setupProfileClient creates and configures the profile client.
func setupProfileClient(
	ctx context.Context,
	cfg aconfig.ChatConfig) (profilev1connect.ProfileServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, common.ServiceTarget{
		Endpoint:              cfg.ProfileServiceURI,
		WorkloadAPITargetPath: cfg.ProfileServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceProfile,
	}, profilev1connect.NewProfileServiceClient)
}

// setupDeviceClient creates and configures the device client.
func setupDeviceClient(
	ctx context.Context,
	cfg aconfig.ChatConfig) (devicev1connect.DeviceServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, common.ServiceTarget{
		Endpoint:              cfg.DeviceServiceURI,
		WorkloadAPITargetPath: cfg.DeviceServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceDevices,
	}, devicev1connect.NewDeviceServiceClient)
}

// setupConnectServer initializes and configures the gRPC server.
func setupConnectServer(ctx context.Context, svc *frame.Service,
	notificationCli notificationv1connect.NotificationServiceClient,
	profileCli profilev1connect.ProfileServiceClient,
	authzMiddleware authz.Middleware,
	opts ...handlers.ServerOption,
) http.Handler {
	securityMan := svc.SecurityManager()

	auth := securityMan.GetAuthorizer(ctx)
	tenancyAccessChecker := authorizer.NewTenancyAccessChecker(auth, authz.NamespaceTenancyAccess)
	tenancyAccessInterceptor := connectInterceptors.NewTenancyAccessInterceptor(tenancyAccessChecker)

	// Automatic tenant-level permission enforcement from proto annotations.
	// This is complementary to the room-level checks in the authz middleware.
	sd := chatServiceDescriptor()
	procMap := permissions.BuildProcedureMap(sd)
	svcPerms := permissions.ForService(sd)
	functionChecker := authorizer.NewFunctionChecker(auth, svcPerms.Namespace)
	functionAccessInterceptor := connectInterceptors.NewFunctionAccessInterceptor(functionChecker, procMap)

	// frame's DefaultList is the only tracer (otelconnect first); the error
	// interceptor is last, closest to the handler, so everything outside it
	// sees the error the client receives.
	defaultInterceptorList, err := connectInterceptors.DefaultList(
		ctx, securityMan.GetAuthenticator(ctx),
		tenancyAccessInterceptor, functionAccessInterceptor, connectserver.ErrorInterceptor())
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not configure interceptors")
	}

	implementation := handlers.NewChatServer(ctx, svc, notificationCli, profileCli, authzMiddleware, opts...)

	server := connect.NewServer(defaultInterceptorList...)
	chatv1connect.RegisterChatServiceHandler(server, implementation)

	mux := http.NewServeMux()
	connectserver.Mount(mux, server, connectserver.Chat())
	mux.Handle("/openapi.yaml", common.NewOpenAPIHandler(chatAPISpecFile, nil))

	return mux
}
