package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/notification/connectrpc/go/v2/notification/v1/notificationv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/stawi/chat/connectrpc/go/v2/chat/v1/chatv1connect"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	"github.com/pitabwire/util"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	aconfig "github.com/stawilabs/chat/apps/default/config"
	"github.com/stawilabs/chat/apps/default/service"
	"github.com/stawilabs/chat/apps/default/service/authz"
	"github.com/stawilabs/chat/apps/default/service/business"
	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/service/stawi"
	"github.com/stawilabs/chat/pkg/chatutil"
	"github.com/stawilabs/chat/pkg/connectserver"
	chattel "github.com/stawilabs/chat/pkg/telemetry"
)

// Constants for pagination and batch sizes.
const (
	// MaxBatchSize defines the maximum number of items to process in a single
	// batch. ChatService's read limit is sized from it.
	MaxBatchSize = connectserver.MaxBatchEvents

	// Default timeout constants.
	defaultTimeout     = 30 * time.Second
	sendEventsTimeout  = 10 * time.Second
	updateStateTimeout = 15 * time.Second
)

type ChatServer struct {
	Service            *frame.Service
	NotificationCli    notificationv1connect.NotificationServiceClient
	ProfileCli         profilev1connect.ProfileServiceClient
	ConnectBusiness    business.ClientStateBusiness
	RoomBusiness       business.RoomBusiness
	MessageBusiness    business.MessageBusiness
	ProposalManagement business.ProposalManagement
	DeviceReplayRepo   repository.DeviceReplayRepository

	// GatewayServiceNames are the service_name claims allowed to act on
	// behalf of a user; see relayCaller.
	GatewayServiceNames []string

	chatv1connect.UnimplementedChatServiceHandler
}

// ServerOption configures optional ChatServer dependencies.
type ServerOption func(*serverOptions)

type serverOptions struct {
	stawiRooms      stawi.Rooms
	stawiAccounts   stawi.AccountResolver
	profileAccounts stawi.ProfileAccounts
	guardianKeys    stawi.GuardianKeys
}

// WithStawi gives the server settlement's RoomService and the profile account
// lookup, enabling Stawi room acts.
func WithStawi(rooms stawi.Rooms, accounts stawi.AccountResolver) ServerOption {
	return func(o *serverOptions) {
		o.stawiRooms = rooms
		o.stawiAccounts = accounts
	}
}

// WithProfileAccounts gives the server settlement's profile account lookup,
// which GetDirectPartnerAccount calls once chat has checked the DM.
func WithProfileAccounts(accounts stawi.ProfileAccounts) ServerOption {
	return func(o *serverOptions) { o.profileAccounts = accounts }
}

// WithGuardianKeys gives the server settlement's guardian key directory,
// which LookupContactGuardianKeys calls once chat has checked the room.
func WithGuardianKeys(keys stawi.GuardianKeys) ServerOption {
	return func(o *serverOptions) { o.guardianKeys = keys }
}

// NewChatServer creates a new ChatServer with the business layers initialized.
func NewChatServer(
	ctx context.Context,
	service *frame.Service,
	notificationCli notificationv1connect.NotificationServiceClient,
	profileCli profilev1connect.ProfileServiceClient,
	authzMiddleware authz.Middleware,
	opts ...ServerOption,
) *ChatServer {
	options := serverOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}

	workMan := service.WorkManager()
	eventsMan := service.EventsManager()
	dbPool := service.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)

	roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
	eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
	outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)
	subRepo := repository.NewRoomSubscriptionRepository(ctx, dbPool, workMan)
	callRepo := repository.NewRoomCallRepository(ctx, dbPool, workMan)
	proposalRepo := repository.NewProposalRepository(ctx, dbPool, workMan)
	deviceReplayRepo := repository.NewDeviceReplayRepository(ctx, dbPool, workMan)
	stawiBindings := repository.NewStawiRoomRepository(ctx, dbPool, workMan)

	rawPresenceCache, ok := service.GetRawCache("presence")
	if !ok {
		rawPresenceCache = cache.NewInMemoryCache()
	}
	presenceCache := cache.NewGenericCache[string, *chatv1.PresenceEvent](rawPresenceCache, nil)

	// Initialize business layers
	subscriptionSvc := business.NewSubscriptionService(service, subRepo)
	callPolicy := callPolicyOf(service.Config())
	serviceChecker := authorizer.NewFunctionChecker(
		service.SecurityManager().GetAuthorizer(ctx), business.ServiceNamespace)
	messageBusiness := business.NewMessageBusiness(
		eventsMan,
		eventRepo,
		outboxRepo,
		subRepo,
		subscriptionSvc,
		authzMiddleware,
		business.WithCallPolicy(callRepo, callPolicy),
		// Always wired: without a settlement client Stawi acts are refused as
		// unavailable, but a room the chain has is still guarded.
		business.WithStawiRooms(business.StawiDeps{
			Rooms:    options.stawiRooms,
			Accounts: options.stawiAccounts,
			RoomRepo: roomRepo,
			Bindings: stawiBindings,
			CallRepo: repository.NewStawiRoomCallRepository(ctx, dbPool, workMan),
		}),
		business.WithServiceCards(serviceChecker), // stawi_card_post gate
	)
	connectBusiness := business.NewConnectBusiness(
		eventsMan, subRepo, eventRepo, subscriptionSvc, authzMiddleware, presenceCache,
	)
	roomBusiness := business.NewRoomBusiness(
		service,
		roomRepo,
		eventRepo,
		subRepo,
		proposalRepo,
		subscriptionSvc,
		eventsMan,
		messageBusiness,
		profileCli,
		authzMiddleware,
		business.WithStawiBindings(stawiBindings),
		business.WithPersonalRooms(serviceChecker), // stawi_room_resolve gate
		business.WithProfileAccounts(options.profileAccounts),
		business.WithGuardianKeys(options.guardianKeys),
	)
	proposalManagement := business.NewRoomProposalManagement(
		proposalRepo,
		roomBusiness,
		subscriptionSvc,
		authzMiddleware,
		business.WithProposalStawiBindings(stawiBindings),
	)

	return &ChatServer{
		Service:            service,
		NotificationCli:    notificationCli,
		ProfileCli:         profileCli,
		ConnectBusiness:    connectBusiness,
		RoomBusiness:       roomBusiness,
		MessageBusiness:    messageBusiness,
		ProposalManagement: proposalManagement,
		DeviceReplayRepo:   deviceReplayRepo,

		GatewayServiceNames: gatewayServiceNamesOf(service.Config()),
	}
}

// gatewayServiceNamesOf is the gateway identities chat's configuration trusts.
func gatewayServiceNamesOf(config any) []string {
	switch c := config.(type) {
	case aconfig.ChatConfig:
		return c.GatewayServiceNames
	case *aconfig.ChatConfig:
		return c.GatewayServiceNames
	default:
		return nil
	}
}

// callPolicyOf is the call policy chat's configuration sets, or the default.
func callPolicyOf(config any) business.CallPolicyConfig {
	var cfg *aconfig.ChatConfig
	switch c := config.(type) {
	case aconfig.ChatConfig:
		cfg = &c
	case *aconfig.ChatConfig:
		cfg = c
	}
	if cfg == nil {
		return business.DefaultCallPolicyConfig()
	}
	return business.CallPolicyConfig{
		DirectCallMemberLimit: cfg.CallDirectMaxParticipants,
		MeshCallMemberLimit:   cfg.CallMeshMaxParticipants,
		MaxVideoPublishers:    cfg.CallMaxVideoPublishers,
	}
}

// toAPIError converts internal errors to appropriate gRPC status codes.
func (ps *ChatServer) toAPIError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	// Check if it's already a connect error (preserves code)
	var connectErr *connect.Error
	if errors.As(err, &connectErr) {
		return connectErr
	}

	// A gRPC status error keeps its code and message. Connect v2 would send
	// it as a bare CodeUnknown; the codes share their numbering.
	if grpcError, ok := status.FromError(err); ok {
		return connect.NewError(connect.Code(grpcError.Code()), grpcError.Message()).WithCause(err)
	}

	// Handle specific error types
	switch {
	case data.ErrorIsNoRows(err):
		return connect.NewError(connect.CodeNotFound, err.Error()).WithCause(err)
	default:
		// Log internal errors for debugging
		util.Log(ctx).WithError(err).Error("Internal server error")
		return connect.NewError(connect.CodeInternal, "internal server error")
	}
}

// withTimeout creates a context with timeout for resource efficiency.
func (ps *ChatServer) withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (ps *ChatServer) SendEvent(
	ctx context.Context,
	req *chatv1.SendEventRequest,
) (*chatv1.SendEventResponse, error) {
	// A service principal (no contact) posts display-only cards through its
	// own, separately authorized path; everyone else must be a contact.
	if claims := security.ClaimsFromContext(ctx); claims != nil && claims.GetContactID() == "" &&
		claims.IsInternalSystem() {
		return ps.sendServiceEvents(ctx, req)
	}

	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	if len(req.GetEvent()) == 0 {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"at least one event must be provided",
		)
	}

	// Limit batch size for resource efficiency
	if len(req.GetEvent()) > MaxBatchSize {
		return nil, connect.Errorf(
			connect.CodeInvalidArgument,
			"too many events: max %d allowed", MaxBatchSize,
		)
	}

	// Create timeout context for the operation
	timeoutCtx, cancel := ps.withTimeout(ctx, sendEventsTimeout)
	defer cancel()

	// Send the events
	acks, err := ps.MessageBusiness.SendEvents(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.SendEventResponse{
		Ack: acks,
	}, nil
}

// sendServiceEvents is SendEvent for a service principal posting cards.
func (ps *ChatServer) sendServiceEvents(
	ctx context.Context,
	req *chatv1.SendEventRequest,
) (*chatv1.SendEventResponse, error) {
	if len(req.GetEvent()) > MaxBatchSize {
		return nil, connect.Errorf(connect.CodeInvalidArgument,
			"too many events: max %d allowed", MaxBatchSize)
	}
	timeoutCtx, cancel := ps.withTimeout(ctx, sendEventsTimeout)
	defer cancel()
	acks, err := ps.MessageBusiness.SendServiceEvents(timeoutCtx, req)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}
	return &chatv1.SendEventResponse{Ack: acks}, nil
}

func (ps *ChatServer) GetHistory(
	ctx context.Context,
	req *chatv1.GetHistoryRequest,
) (*chatv1.GetHistoryResponse, error) {
	// Validate authentication
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	// Create timeout context for the operation
	timeoutCtx, cancel := ps.withTimeout(ctx, updateStateTimeout)
	defer cancel()

	events, err := ps.MessageBusiness.GetHistory(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.GetHistoryResponse{
		Events:     events,
		NextCursor: nextCursorFromEvents(events),
		PrevCursor: prevCursorFromEvents(events),
	}, nil
}

func (ps *ChatServer) GetEvent(
	ctx context.Context,
	req *chatv1.GetEventRequest,
) (*chatv1.GetEventResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	if req.GetEventId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"event_id must be specified",
		)
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	event, err := ps.MessageBusiness.GetMessage(timeoutCtx, req.GetEventId(), authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.GetEventResponse{
		Event: event.ToAPI(ctx, models.NewPayloadConverter()),
	}, nil
}

func (ps *ChatServer) GetRoom(
	ctx context.Context,
	req *chatv1.GetRoomRequest,
) (*chatv1.GetRoomResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	room, err := ps.RoomBusiness.GetRoom(timeoutCtx, req.GetRoomId(), authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.GetRoomResponse{
		Room: room,
	}, nil
}

// LookupContactGuardianKeys answers the guardian keys of a person the caller
// shares a room with. Only a person (a contact) asks; the room decides the
// rest.
func (ps *ChatServer) LookupContactGuardianKeys(
	ctx context.Context,
	req *chatv1.LookupContactGuardianKeysRequest,
) (*chatv1.LookupContactGuardianKeysResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetRoomId() == "" || req.GetProfileId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "room_id and profile_id must be specified")
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	resp, err := ps.RoomBusiness.LookupContactGuardianKeys(
		timeoutCtx, req.GetRoomId(), req.GetProfileId(), authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}
	return resp, nil
}

// GetDirectPartnerAccount answers the Stawi account of the other person in
// the caller's DM. Only a person (a contact) asks; the room decides the rest.
func (ps *ChatServer) GetDirectPartnerAccount(
	ctx context.Context,
	req *chatv1.GetDirectPartnerAccountRequest,
) (*chatv1.GetDirectPartnerAccountResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetRoomId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "room_id must be specified")
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	resp, err := ps.RoomBusiness.GetDirectPartnerAccount(timeoutCtx, req.GetRoomId(), authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}
	return resp, nil
}

func (ps *ChatServer) CreateRoom(
	ctx context.Context,
	req *chatv1.CreateRoomRequest,
) (*chatv1.CreateRoomResponse, error) {
	// A contactless internal caller (a service principal) never creates a
	// group or channel here: its CreateRoom is always a personal-room
	// resolution (a person's DM, or its own room with a person), authorized
	// by stawi_room_resolve. Any other type it asks for is refused.
	if claims := security.ClaimsFromContext(ctx); claims != nil && claims.GetContactID() == "" &&
		claims.IsInternalSystem() {
		if req == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "request cannot be nil")
		}
		timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
		defer cancel()
		room, err := ps.RoomBusiness.ResolvePersonalRoom(timeoutCtx, req)
		if err != nil {
			return nil, ps.toAPIError(ctx, err)
		}
		return &chatv1.CreateRoomResponse{Room: room}, nil
	}

	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		"room_name":           req.GetName(),
		chatutil.KeyProfileID: authenticatedContact.GetProfileId(),
	}).Debug("CreateRoom request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	room, err := ps.RoomBusiness.CreateRoom(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, room.GetId()).Debug("CreateRoom success")

	return &chatv1.CreateRoomResponse{
		Room: room,
	}, nil
}

func (ps *ChatServer) SearchRooms(
	ctx context.Context,
	req *chatv1.SearchRoomsRequest,
	stream chatv1connect.ChatServiceSearchRoomsServerStream,
) error {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return err
	}

	// Input validation
	if req == nil {
		return connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	util.Log(ctx).WithField("query", req.GetQuery()).Debug("SearchRooms request")

	rooms, err := ps.RoomBusiness.SearchRooms(ctx, req, authenticatedContact)
	if err != nil {
		return err
	}

	util.Log(ctx).WithField("result_count", len(rooms)).Debug("SearchRooms success")

	// Send all rooms in a single response
	return stream.Send(&chatv1.SearchRoomsResponse{
		Data:       rooms,
		NextCursor: nextCursorFromRooms(rooms),
		PrevCursor: prevCursorFromRooms(rooms),
	})
}

func (ps *ChatServer) UpdateRoom(
	ctx context.Context,
	req *chatv1.UpdateRoomRequest,
) (*chatv1.UpdateRoomResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID:    req.GetRoomId(),
		chatutil.KeyProfileID: authenticatedContact.GetProfileId(),
	}).Debug("UpdateRoom request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	room, err := ps.RoomBusiness.UpdateRoom(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("UpdateRoom success")

	return &chatv1.UpdateRoomResponse{
		Room: room,
	}, nil
}

func (ps *ChatServer) DeleteRoom(
	ctx context.Context,
	req *chatv1.DeleteRoomRequest,
) (*chatv1.DeleteRoomResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID:    req.GetRoomId(),
		chatutil.KeyProfileID: authenticatedContact.GetProfileId(),
	}).Debug("DeleteRoom request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	err = ps.RoomBusiness.DeleteRoom(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("DeleteRoom success")

	return &chatv1.DeleteRoomResponse{}, nil
}

//nolint:dupl // structurally similar to RemoveRoomSubscriptions but differs in types and business method
func (ps *ChatServer) AddRoomSubscriptions(
	ctx context.Context,
	req *chatv1.AddRoomSubscriptionsRequest,
) (*chatv1.AddRoomSubscriptionsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID: req.GetRoomId(),
		"member_count":     len(req.GetMembers()),
	}).Debug("AddRoomSubscriptions request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	err = ps.RoomBusiness.AddRoomSubscriptions(timeoutCtx, req, authenticatedContact)
	if err != nil {
		// Check for partial batch error - some members added, some failed
		if pbe, ok := service.IsPartialBatchError(err); ok {
			return &chatv1.AddRoomSubscriptionsResponse{
				RoomId: req.GetRoomId(),
				Error: &commonv1.ErrorDetail{
					Code:    int32(connect.CodeInvalidArgument),
					Message: pbe.Error(),
				},
			}, nil
		}
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("AddRoomSubscriptions success")

	return &chatv1.AddRoomSubscriptionsResponse{
		RoomId: req.GetRoomId(),
	}, nil
}

//nolint:dupl // structurally similar to AddRoomSubscriptions but differs in types and business method
func (ps *ChatServer) RemoveRoomSubscriptions(
	ctx context.Context,
	req *chatv1.RemoveRoomSubscriptionsRequest,
) (*chatv1.RemoveRoomSubscriptionsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID:   req.GetRoomId(),
		"subscription_count": len(req.GetSubscriptionId()),
	}).Debug("RemoveRoomSubscriptions request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	err = ps.RoomBusiness.RemoveRoomSubscriptions(timeoutCtx, req, authenticatedContact)
	if err != nil {
		// Check for partial batch error - some removals succeeded, some failed lookup
		if pbe, ok := service.IsPartialBatchError(err); ok {
			return &chatv1.RemoveRoomSubscriptionsResponse{
				RoomId: req.GetRoomId(),
				Error: &commonv1.ErrorDetail{
					Code:    int32(connect.CodeInvalidArgument),
					Message: pbe.Error(),
				},
			}, nil
		}
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("RemoveRoomSubscriptions success")

	return &chatv1.RemoveRoomSubscriptionsResponse{
		RoomId: req.GetRoomId(),
	}, nil
}

func (ps *ChatServer) UpdateSubscriptionRole(
	ctx context.Context,
	req *chatv1.UpdateSubscriptionRoleRequest,
) (*chatv1.UpdateSubscriptionRoleResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID:         req.GetRoomId(),
		chatutil.KeySubscriptionID: req.GetSubscriptionId(),
		"new_roles":                req.GetRoles(),
	}).Debug("UpdateSubscriptionRole request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	err = ps.RoomBusiness.UpdateSubscriptionRole(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("UpdateSubscriptionRole success")

	return &chatv1.UpdateSubscriptionRoleResponse{}, nil
}

func (ps *ChatServer) SearchRoomSubscriptions(
	ctx context.Context,
	req *chatv1.SearchRoomSubscriptionsRequest,
) (*chatv1.SearchRoomSubscriptionsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	util.Log(ctx).WithField(chatutil.KeyRoomID, req.GetRoomId()).Debug("SearchRoomSubscriptions request")

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	subscriptions, err := ps.RoomBusiness.SearchRoomSubscriptions(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	util.Log(ctx).WithFields(map[string]any{
		chatutil.KeyRoomID: req.GetRoomId(),
		"result_count":     len(subscriptions),
	}).Debug("SearchRoomSubscriptions success")

	return &chatv1.SearchRoomSubscriptionsResponse{
		RoomId:     req.GetRoomId(),
		Members:    subscriptions,
		NextCursor: nextCursorFromSubscriptions(subscriptions),
		PrevCursor: prevCursorFromSubscriptions(subscriptions),
	}, nil
}

func (ps *ChatServer) GetSubscriptionSettings(
	ctx context.Context,
	req *chatv1.GetSubscriptionSettingsRequest,
) (*chatv1.GetSubscriptionSettingsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	// Look up the caller's subscription for this room
	sub, subErr := ps.RoomBusiness.GetSubscriptionForContact(ctx, req.GetRoomId(), authenticatedContact)
	if subErr != nil {
		return nil, ps.toAPIError(ctx, subErr)
	}

	return &chatv1.GetSubscriptionSettingsResponse{
		Settings: sub.ToSettings(),
	}, nil
}

func (ps *ChatServer) UpdateSubscriptionSettings(
	ctx context.Context,
	req *chatv1.UpdateSubscriptionSettingsRequest,
) (*chatv1.UpdateSubscriptionSettingsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	settings, err := ps.RoomBusiness.UpdateSubscriptionSettings(timeoutCtx, req, authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.UpdateSubscriptionSettingsResponse{
		Settings: settings,
	}, nil
}

// ListProposals returns proposals for a room, optionally filtered by state.
func (ps *ChatServer) ListProposals(
	ctx context.Context,
	req *chatv1.ListProposalsRequest,
) (*chatv1.ListProposalsResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	// Get pending proposals (business layer handles access checks)
	proposals, err := ps.ProposalManagement.ListPending(ctx, req.GetRoomId(), authenticatedContact)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	// Convert models to API types
	apiProposals := make([]*chatv1.Proposal, 0, len(proposals))
	for _, p := range proposals {
		apiProposals = append(apiProposals, proposalToAPI(p))
	}

	return &chatv1.ListProposalsResponse{
		Proposals: apiProposals,
	}, nil
}

// SubmitProposal handles approval or rejection of a proposal.
func (ps *ChatServer) SubmitProposal(
	ctx context.Context,
	req *chatv1.SubmitProposalRequest,
) (*chatv1.SubmitProposalResponse, error) {
	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return nil, err
	}

	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	if req.GetRoomId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"room_id must be specified",
		)
	}

	if req.GetProposalId() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"proposal_id must be specified",
		)
	}

	// Process based on action
	switch req.GetAction() {
	case chatv1.ProposalAction_PROPOSAL_ACTION_APPROVE:
		err = ps.ProposalManagement.Approve(
			ctx,
			req.GetRoomId(),
			req.GetProposalId(),
			authenticatedContact,
		)
	case chatv1.ProposalAction_PROPOSAL_ACTION_REJECT:
		err = ps.ProposalManagement.Reject(
			ctx,
			req.GetRoomId(),
			req.GetProposalId(),
			req.GetReason(),
			authenticatedContact,
		)
	case chatv1.ProposalAction_PROPOSAL_ACTION_UNSPECIFIED:
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"action must be APPROVE or REJECT",
		)
	}

	if err != nil {
		// Return error in response for expected errors
		if isProposalError(err) {
			return &chatv1.SubmitProposalResponse{
				Error: &commonv1.ErrorDetail{
					Code:    int32(connect.CodeOf(err)), //nolint:gosec // connect codes fit in int32
					Message: err.Error(),
				},
			}, nil
		}
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.SubmitProposalResponse{}, nil
}

// Live handles client realtime updates (typing indicators, presence, read receipts).
func (ps *ChatServer) Live(
	ctx context.Context,
	req *chatv1.LiveRequest,
) (*chatv1.LiveResponse, error) {
	// Input validation
	if req == nil {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"request cannot be nil",
		)
	}

	util.Log(ctx).WithField("client_state_count", len(req.GetClientStates())).Debug("Live request")

	// Validate client states
	if len(req.GetClientStates()) == 0 {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			status.Error(codes.InvalidArgument, "at least one client state must be provided").Error(),
		)
	}

	// Limit batch size for resource efficiency
	if len(req.GetClientStates()) > MaxBatchSize {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			status.Error(codes.InvalidArgument, fmt.Sprintf("too many client states: max %d allowed", MaxBatchSize)).
				Error(),
		)
	}

	authenticatedContact, err := ps.liveRequestSource(ctx, req)
	if err != nil {
		return nil, err
	}

	// Process each client state
	var errorList []string

	for i, clientState := range req.GetClientStates() {
		if clientState == nil {
			errorList = append(errorList, fmt.Sprintf("client state at index %d is nil", i))
			continue
		}

		// Validate and process the client state
		if processErr := ps.processClientState(ctx, clientState, authenticatedContact); processErr != nil {
			errorList = append(errorList, fmt.Sprintf("client state at index %d: %v", i, processErr))
			continue
		}
	}

	// Prepare response with aggregated error details
	response := &chatv1.LiveResponse{}

	if len(errorList) > 0 {
		total := len(req.GetClientStates())
		failed := len(errorList)
		succeeded := total - failed

		response.Error = &commonv1.ErrorDetail{
			Code: int32(connect.CodeInvalidArgument),
			Message: fmt.Sprintf(
				"partial batch failure: %d/%d client states failed: %s",
				failed, total, strings.Join(errorList, "; ")),
		}

		// If all failed, return error via gRPC status
		if succeeded == 0 {
			return nil, connect.Errorf(
				connect.CodeInvalidArgument,
				"all %d client states failed: %s", failed, strings.Join(errorList, "; "),
			)
		}
	}

	return response, nil
}

// Helper methods

// processClientState handles individual client state processing with comprehensive validation.
func (ps *ChatServer) processClientState(
	ctx context.Context,
	clientCommand *chatv1.ClientCommand,
	authenticatedContact *commonv1.ContactLink,
) error {
	// Process different state types
	switch state := clientCommand.GetState().(type) {
	case *chatv1.ClientCommand_ReadMarker:
		return ps.processReadMarkerState(ctx, state.ReadMarker, authenticatedContact)
	case *chatv1.ClientCommand_Event:
		return ps.processRoomEventState(ctx, state.Event, authenticatedContact)
	case *chatv1.ClientCommand_Receipt:
		return ps.processDeliveryReceiptState(ctx, state.Receipt, authenticatedContact)
	case *chatv1.ClientCommand_Typing:
		return ps.processTypingState(ctx, state.Typing, authenticatedContact)
	case *chatv1.ClientCommand_Presence:
		return ps.processPresenceState(ctx, state.Presence, authenticatedContact)
	default:
		util.Log(ctx).WithFields(map[string]any{
			"auth":       authenticatedContact,
			"state_type": fmt.Sprintf("%T", state),
		}).Warn("Unknown client command type received")
		return fmt.Errorf("unsupported client command type: %T", state)
	}
}

// processDeliveryReceiptState handles receipt acknowledgments.
func (ps *ChatServer) processDeliveryReceiptState(
	ctx context.Context,
	receipt *chatv1.ReceiptEvent,
	authenticatedContact *commonv1.ContactLink,
) error {
	if receipt == nil {
		return errors.New("receipt event cannot be nil")
	}

	// Validate event_ids are provided
	if len(receipt.GetEventId()) == 0 {
		return errors.New("at least one event_id must be provided")
	}

	// Process delivery receipts for each event
	err := ps.ConnectBusiness.UpdateDeliveryReceipt(
		ctx,
		receipt.GetRoomId(),
		authenticatedContact,
		receipt.GetEventId()...)
	if err != nil {
		return fmt.Errorf("failed to update delivery receipts for events: %w", err)
	}

	return nil
}

// processReadMarkerState handles read marker updates.
func (ps *ChatServer) processReadMarkerState(
	ctx context.Context,
	readMarker *chatv1.ReadMarker,
	authenticatedContact *commonv1.ContactLink,
) error {
	if readMarker == nil {
		return errors.New("read marker event cannot be nil")
	}

	if readMarker.GetUpToEventId() == "" {
		return errors.New("up_to_event_id must be specified")
	}

	// Mark messages as read up to the specified event
	if err := ps.ConnectBusiness.UpdateReadMarker(
		ctx,
		readMarker.GetRoomId(),
		authenticatedContact,
		readMarker.GetUpToEventId(),
	); err != nil {
		return fmt.Errorf("failed to mark messages as read: %w", err)
	}

	return nil
}

// processTypingState handles typing indicators.
func (ps *ChatServer) processTypingState(
	ctx context.Context,
	typing *chatv1.TypingEvent,
	authenticatedContact *commonv1.ContactLink,
) error {
	if typing == nil {
		return errors.New("typing event cannot be nil")
	}

	if typing.GetRoomId() == "" {
		return errors.New("room_id must be specified")
	}

	// Set timestamp if not provided
	if typing.GetSince() == nil {
		typing.Since = timestamppb.Now()
	}

	// Send typing indicator
	if err := ps.ConnectBusiness.UpdateTypingIndicator(
		ctx,
		typing.GetRoomId(),
		authenticatedContact,
		typing.GetTyping(),
	); err != nil {
		return fmt.Errorf("failed to send typing indicator: %w", err)
	}

	return nil
}

// processPresenceState handles presence updates.
func (ps *ChatServer) processPresenceState(
	ctx context.Context,
	presence *chatv1.PresenceEvent,
	authenticatedContact *commonv1.ContactLink,
) error {
	if presence == nil {
		return errors.New("presence event cannot be nil")
	}

	// Set timestamp if not provided
	if presence.GetLastActive() == nil {
		presence.LastActive = timestamppb.Now()
	}

	// Create presence event
	presenceEvent := &chatv1.PresenceEvent{
		Source:     authenticatedContact,
		Status:     presence.GetStatus(),
		StatusMsg:  presence.GetStatusMsg(),
		LastActive: timestamppb.Now(),
	}

	// Send presence update
	if err := ps.ConnectBusiness.UpdatePresence(ctx, presenceEvent); err != nil {
		return fmt.Errorf("failed to send presence update: %w", err)
	}

	return nil
}

// relayCaller returns the claims of the gateway's service principal, the only
// caller that may act on behalf of a user it names. Any other caller, including
// other internal principals, acts only as itself.
func (ps *ChatServer) relayCaller(ctx context.Context) (*security.AuthenticationClaims, bool) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil || !claims.IsInternalSystem() || claims.GetProfileID() == "" {
		return nil, false
	}
	serviceName := claims.GetServiceName()
	if serviceName == "" || !slices.Contains(ps.GatewayServiceNames, serviceName) {
		return nil, false
	}
	return claims, true
}

func (ps *ChatServer) liveRequestSource(
	ctx context.Context,
	req *chatv1.LiveRequest,
) (*commonv1.ContactLink, error) {
	source := req.GetSource()
	relay, isRelay := ps.relayCaller(ctx)
	if !isRelay || source == nil {
		return chatutil.AuthContactLink(ctx)
	}

	if err := chatutil.IsValidContactLink(source); err != nil {
		return nil, err
	}

	// The gateway forwards events on behalf of an authenticated user. Require
	// a real platform identity (profile_id) for the impersonated source —
	// IsValidContactLink alone accepts a contact_id-only link, which would let
	// the relay assert an unverified identity. Downstream SendEvents still
	// enforces that this source has an active subscription to the target room.
	if source.GetProfileId() == "" {
		return nil, connect.NewError(connect.CodePermissionDenied,
			"impersonated source must carry a profile_id")
	}

	// Audit the impersonation for non-repudiation.
	util.Log(ctx).WithFields(map[string]any{
		"internal_caller":      relay.GetProfileID(),
		"internal_service":     relay.GetServiceName(),
		"impersonated_as":      source.GetProfileId(),
		"impersonated_contact": source.GetContactId(),
	}).Info("gateway sending on behalf of user")

	return source, nil
}

func nextCursorFromEvents(events []*chatv1.RoomEvent) string {
	if len(events) == 0 {
		return ""
	}

	return events[len(events)-1].GetId()
}

func prevCursorFromEvents(events []*chatv1.RoomEvent) string {
	if len(events) == 0 {
		return ""
	}

	return events[0].GetId()
}

func nextCursorFromRooms(rooms []*chatv1.Room) string {
	if len(rooms) == 0 {
		return ""
	}

	return rooms[len(rooms)-1].GetId()
}

func prevCursorFromRooms(rooms []*chatv1.Room) string {
	if len(rooms) == 0 {
		return ""
	}

	return rooms[0].GetId()
}

func nextCursorFromSubscriptions(subscriptions []*chatv1.RoomSubscription) string {
	if len(subscriptions) == 0 {
		return ""
	}

	return subscriptions[len(subscriptions)-1].GetId()
}

func prevCursorFromSubscriptions(subscriptions []*chatv1.RoomSubscription) string {
	if len(subscriptions) == 0 {
		return ""
	}

	return subscriptions[0].GetId()
}

// processRoomEventState handles room events (messages, etc.)
func (ps *ChatServer) processRoomEventState(
	ctx context.Context,
	roomEvent *chatv1.RoomEvent,
	sender *commonv1.ContactLink,
) error {
	if roomEvent == nil {
		return errors.New("room event cannot be nil")
	}

	// Set timestamp if not provided
	if roomEvent.GetSentAt() == nil {
		roomEvent.SentAt = timestamppb.Now()
	}

	// Send the event using the message business layer
	sendReq := &chatv1.SendEventRequest{
		Event: []*chatv1.RoomEvent{roomEvent},
	}

	_, err := ps.MessageBusiness.SendEvents(ctx, sendReq, sender)
	if err != nil {
		return fmt.Errorf("failed to send room event: %w", err)
	}

	return nil
}

// proposalToAPI converts a models.Proposal to a chatv1.Proposal.
func proposalToAPI(p *models.Proposal) *chatv1.Proposal {
	proposal := &chatv1.Proposal{
		Id:          p.ID,
		RoomId:      p.ScopeID,
		Type:        proposalTypeToAPI(p.ProposalType),
		State:       proposalStateToAPI(p.State),
		RequestedBy: p.RequestedBy,
		CreatedAt:   timestamppb.New(p.CreatedAt),
		ExpiresAt:   timestamppb.New(p.ExpiresAt),
	}

	// Convert payload map to structpb
	if p.Payload != nil {
		if payload, err := structpb.NewStruct(p.Payload); err == nil {
			proposal.Payload = payload
		}
	}

	// Set optional fields
	if p.ResolvedBy != "" {
		proposal.ResolvedBy = &p.ResolvedBy
	}
	if p.ResolvedAt != nil {
		proposal.ResolvedAt = timestamppb.New(*p.ResolvedAt)
	}
	if p.Reason != "" {
		proposal.Reason = &p.Reason
	}

	return proposal
}

// proposalTypeToAPI converts models.ProposalType to chatv1.ProposalType.
func proposalTypeToAPI(t models.ProposalType) chatv1.ProposalType {
	switch t {
	case models.ProposalTypeUpdateRoom:
		return chatv1.ProposalType_PROPOSAL_TYPE_UPDATE_ROOM
	case models.ProposalTypeDeleteRoom:
		return chatv1.ProposalType_PROPOSAL_TYPE_DELETE_ROOM
	case models.ProposalTypeAddSubscriptions:
		return chatv1.ProposalType_PROPOSAL_TYPE_ADD_SUBSCRIPTIONS
	case models.ProposalTypeRemoveSubscriptions:
		return chatv1.ProposalType_PROPOSAL_TYPE_REMOVE_SUBSCRIPTIONS
	case models.ProposalTypeUpdateSubscriptionRole:
		return chatv1.ProposalType_PROPOSAL_TYPE_UPDATE_SUBSCRIPTION_ROLE
	default:
		return chatv1.ProposalType_PROPOSAL_TYPE_UNSPECIFIED
	}
}

// proposalStateToAPI converts models.ProposalState to chatv1.ProposalState.
func proposalStateToAPI(s models.ProposalState) chatv1.ProposalState {
	switch s {
	case models.ProposalStatePending:
		return chatv1.ProposalState_PROPOSAL_STATE_PENDING
	case models.ProposalStateApproved:
		return chatv1.ProposalState_PROPOSAL_STATE_APPROVED
	case models.ProposalStateRejected:
		return chatv1.ProposalState_PROPOSAL_STATE_REJECTED
	case models.ProposalStateExpired:
		return chatv1.ProposalState_PROPOSAL_STATE_EXPIRED
	default:
		return chatv1.ProposalState_PROPOSAL_STATE_UNSPECIFIED
	}
}

// isProposalError returns true if the error is a known proposal error.
func isProposalError(err error) bool {
	return errors.Is(err, service.ErrProposalNotFound) ||
		errors.Is(err, service.ErrProposalNotPending) ||
		errors.Is(err, service.ErrProposalExpired) ||
		errors.Is(err, service.ErrProposalApprovalDenied)
}

// -----------------------------------------------------
// Device Replay Handlers
// -----------------------------------------------------

// replayProfileID is the profile whose device replay log a request reads. The
// gateway resumes a device's stream with its own service token and names the
// user in profile_id; it is trusted under the same rule as Live sources. Any
// other caller reads only its own log, whatever profile_id it sends.
func (ps *ChatServer) replayProfileID(ctx context.Context, requested string) (string, error) {
	if relay, isRelay := ps.relayCaller(ctx); isRelay {
		if requested == "" {
			return "", connect.NewError(connect.CodeInvalidArgument,
				"profile_id is required when the gateway reads a device replay log")
		}
		util.Log(ctx).WithFields(map[string]any{
			"internal_caller":  relay.GetProfileID(),
			"internal_service": relay.GetServiceName(),
			"impersonated_as":  requested,
		}).Debug("gateway reading device replay on behalf of user")
		return requested, nil
	}

	authenticatedContact, err := chatutil.AuthContactLink(ctx)
	if err != nil {
		return "", err
	}
	return authenticatedContact.GetProfileId(), nil
}

func (ps *ChatServer) ResolveReplayCursor(
	ctx context.Context,
	req *chatv1.ResolveReplayCursorRequest,
) (*chatv1.ResolveReplayCursorResponse, error) {
	profileID, err := ps.replayProfileID(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}

	chattel.ReplayCursorResolvedCounter.Add(ctx, 1)
	startTime := time.Now()
	defer func() {
		chattel.ReplayLatencyHistogram.Record(ctx, float64(time.Since(startTime).Milliseconds()))
	}()

	deviceID := req.GetDeviceId()
	token := req.GetToken()

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	// Try cursor-based lookup first.
	entry, err := ps.DeviceReplayRepo.GetByCursor(timeoutCtx, profileID, deviceID, token)
	if err == nil && entry != nil {
		return &chatv1.ResolveReplayCursorResponse{
			Cursor: entry.GetID(),
			Found:  true,
		}, nil
	}
	if err != nil && !data.ErrorIsNoRows(err) {
		return nil, ps.toAPIError(ctx, err)
	}

	// Fall back to event-ID-based lookup (rolling upgrade support).
	entry, err = ps.DeviceReplayRepo.GetByEventID(timeoutCtx, profileID, deviceID, token)
	if err == nil && entry != nil {
		return &chatv1.ResolveReplayCursorResponse{
			Cursor: entry.GetID(),
			Found:  true,
		}, nil
	}
	if err != nil && !data.ErrorIsNoRows(err) {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.ResolveReplayCursorResponse{
		Cursor: "",
		Found:  false,
	}, nil
}

func (ps *ChatServer) GetLatestReplayCursor(
	ctx context.Context,
	req *chatv1.GetLatestReplayCursorRequest,
) (*chatv1.GetLatestReplayCursorResponse, error) {
	profileID, err := ps.replayProfileID(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	cursor, err := ps.DeviceReplayRepo.GetLatestCursor(
		timeoutCtx,
		profileID,
		req.GetDeviceId(),
	)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	return &chatv1.GetLatestReplayCursorResponse{
		Cursor: cursor,
	}, nil
}

func (ps *ChatServer) ListReplayEvents(
	ctx context.Context,
	req *chatv1.ListReplayEventsRequest,
) (*chatv1.ListReplayEventsResponse, error) {
	profileID, err := ps.replayProfileID(ctx, req.GetProfileId())
	if err != nil {
		return nil, err
	}

	chattel.ReplayEventsListedCounter.Add(ctx, 1)
	startTime := time.Now()
	defer func() {
		chattel.ReplayLatencyHistogram.Record(ctx, float64(time.Since(startTime).Milliseconds()))
	}()

	timeoutCtx, cancel := ps.withTimeout(ctx, defaultTimeout)
	defer cancel()

	limit := int(req.GetLimit())
	if limit <= 0 || limit > MaxBatchSize {
		limit = MaxBatchSize
	}

	entries, err := ps.DeviceReplayRepo.ListAfterCursor(
		timeoutCtx,
		profileID,
		req.GetDeviceId(),
		req.GetAfterCursor(),
		req.GetUpperBoundCursor(),
		limit,
	)
	if err != nil {
		return nil, ps.toAPIError(ctx, err)
	}

	replayEntries := make([]*chatv1.ReplayEntry, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		replayEntries = append(replayEntries, &chatv1.ReplayEntry{
			Cursor:       entry.GetID(),
			ResponseData: entry.ResponseData,
		})
	}

	return &chatv1.ListReplayEventsResponse{
		Entries: replayEntries,
	}, nil
}
