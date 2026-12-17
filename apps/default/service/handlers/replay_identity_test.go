package handlers_test

import (
	"context"
	"testing"
	"time"

	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/stawilabs/chat/apps/default/service/handlers"
	"github.com/stawilabs/chat/apps/default/service/models"
)

const gatewayServiceName = "service_chat_gateway"

// withGatewayAuth is the gateway's own service token as chat sees it: an
// internal principal with a service_name and no contact.
func withGatewayAuth(ctx context.Context, serviceName string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID:    testTenantID,
		PartitionID: testPartitionID,
		ServiceName: serviceName,
		Roles:       []string{"internal"},
	}
	claims.Subject = util.IDString()
	return claims.ClaimsToContext(ctx)
}

func (s *ChatServerTestSuite) seedReplay(
	ctx context.Context, t *testing.T, chatServer *handlers.ChatServer, profileID, deviceID string, count int,
) []*models.DeviceReplayEvent {
	t.Helper()
	entries := make([]*models.DeviceReplayEvent, 0, count)
	for idx := range count {
		response := &chatv1.StreamResponse{
			Id:        util.IDString(),
			Timestamp: timestamppb.Now(),
			Payload: &chatv1.StreamResponse_Message{
				Message: &chatv1.RoomEvent{Id: util.IDString(), RoomId: util.IDString(), SentAt: timestamppb.Now()},
			},
		}
		payload, err := proto.Marshal(response)
		require.NoError(t, err)
		entry := &models.DeviceReplayEvent{
			ProfileID:    profileID,
			DeviceID:     deviceID,
			EventID:      response.GetId(),
			RoomID:       util.IDString(),
			EventType:    int32(chatv1.RoomEventType_ROOM_EVENT_TYPE_MESSAGE.Number()),
			ResponseData: payload,
		}
		entry.GenID(ctx)
		entry.CreatedAt = time.Now().Add(-time.Duration(count-idx) * time.Minute)
		entries = append(entries, entry)
	}
	require.NoError(t, chatServer.DeviceReplayRepo.CreateIgnoringDuplicates(ctx, entries))
	return entries
}

// The gateway resumes a device's stream with its own service token and names
// the user in profile_id; chat must read that user's replay log.
func (s *ChatServerTestSuite) TestReplay_GatewayReadsNamedUsersLog() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		chatServer := handlers.NewChatServer(ctx, svc, nil, nil, s.AuthzMiddleware)

		userID := util.IDString()
		deviceID := util.IDString()
		entries := s.seedReplay(ctx, t, chatServer, userID, deviceID, 3)

		gatewayCtx := withGatewayAuth(ctx, gatewayServiceName)

		resolved, err := chatServer.ResolveReplayCursor(gatewayCtx, &chatv1.ResolveReplayCursorRequest{
			ProfileId: userID, DeviceId: deviceID, Token: entries[0].EventID,
		})
		require.NoError(t, err)
		require.True(t, resolved.GetFound(), "the gateway must resolve the user's resume token")
		require.Equal(t, entries[0].GetID(), resolved.GetCursor())

		latest, err := chatServer.GetLatestReplayCursor(gatewayCtx, &chatv1.GetLatestReplayCursorRequest{
			ProfileId: userID, DeviceId: deviceID,
		})
		require.NoError(t, err)
		require.NotEmpty(t, latest.GetCursor(), "the gateway must see the user's replay boundary")

		listed, err := chatServer.ListReplayEvents(gatewayCtx, &chatv1.ListReplayEventsRequest{
			ProfileId: userID, DeviceId: deviceID, AfterCursor: resolved.GetCursor(),
			UpperBoundCursor: latest.GetCursor(), Limit: 10,
		})
		require.NoError(t, err)
		require.Len(t, listed.GetEntries(), 2, "replay lists the user's entries after the cursor")

		_, err = chatServer.ListReplayEvents(gatewayCtx, &chatv1.ListReplayEventsRequest{DeviceId: deviceID})
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "the gateway must name a profile")
	})
}

// No caller but the gateway may read another profile's replay log.
func (s *ChatServerTestSuite) TestReplay_OtherCallersReadOnlyTheirOwnLog() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		chatServer := handlers.NewChatServer(ctx, svc, nil, nil, s.AuthzMiddleware)

		victimID := util.IDString()
		deviceID := util.IDString()
		s.seedReplay(ctx, t, chatServer, victimID, deviceID, 2)

		req := &chatv1.ListReplayEventsRequest{ProfileId: victimID, DeviceId: deviceID, Limit: 10}

		personCtx := s.WithAuthClaims(ctx, testTenantID, testPartitionID, util.IDString())
		listed, err := chatServer.ListReplayEvents(personCtx, req)
		require.NoError(t, err)
		require.Empty(t, listed.GetEntries(), "a person reads only their own log")

		_, err = chatServer.ListReplayEvents(withGatewayAuth(ctx, "service_other"), req)
		require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err),
			"an internal principal that is not the gateway cannot read for a user")
	})
}
