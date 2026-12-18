package events_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/stawilabs/chat/apps/default/service/events"
	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/tests"
)

const factQueueName = "chat.room.event.published"

type RoomEventPublishedTestSuite struct {
	tests.BaseTestSuite
}

func TestRoomEventPublishedTestSuite(t *testing.T) {
	suite.Run(t, new(RoomEventPublishedTestSuite))
}

// recordingPublisher records everything published to the fact queue.
type recordingPublisher struct {
	published []*events.RoomEventPublishedFact
	headers   []map[string]string
	// claimMeta is what Frame's publisher copies from the context claims into the
	// message headers (queue/publisher.go: AsMetadata); nil when ctx had no claims.
	claimMeta []map[string]string
}

func (r *recordingPublisher) Initiated() bool              { return true }
func (r *recordingPublisher) Ref() string                  { return factQueueName }
func (r *recordingPublisher) Init(_ context.Context) error { return nil }
func (r *recordingPublisher) Stop(_ context.Context) error { return nil }
func (r *recordingPublisher) As(_ any) bool                { return false }

func (r *recordingPublisher) Publish(ctx context.Context, payload any, headers ...map[string]string) error {
	var meta map[string]string
	if claims := security.ClaimsFromContext(ctx); claims != nil {
		meta = claims.AsMetadata()
	}
	r.claimMeta = append(r.claimMeta, meta)
	// Round-trip through JSON exactly as the queue does, so the test asserts
	// on the bytes a consumer receives rather than on the in-process struct.
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	fact := &events.RoomEventPublishedFact{}
	if umErr := json.Unmarshal(raw, fact); umErr != nil {
		return umErr
	}
	r.published = append(r.published, fact)
	if len(headers) > 0 {
		r.headers = append(r.headers, headers[0])
	}
	return nil
}

// stubQueueManager hands out the recording publisher for the fact queue.
type stubQueueManager struct {
	publisher *recordingPublisher
	// byName, when set, hands out a distinct publisher per queue name.
	byName map[string]*recordingPublisher
}

func (m *stubQueueManager) AddPublisher(_ context.Context, _ string, _ string) error { return nil }
func (m *stubQueueManager) DiscardPublisher(_ context.Context, _ string) error       { return nil }
func (m *stubQueueManager) AddSubscriber(
	_ context.Context, _ string, _ string, _ ...queue.SubscribeWorker,
) error {
	return nil
}
func (m *stubQueueManager) DiscardSubscriber(_ context.Context, _ string) error { return nil }
func (m *stubQueueManager) GetSubscriber(_ string) (queue.Subscriber, error) {
	return nil, nil //nolint:nilnil // stub returns nil for both values
}
func (m *stubQueueManager) Publish(_ context.Context, _ string, _ any, _ ...map[string]string) error {
	return nil
}
func (m *stubQueueManager) Init(_ context.Context) error  { return nil }
func (m *stubQueueManager) Close(_ context.Context) error { return nil }
func (m *stubQueueManager) GetPublisher(name string) (queue.Publisher, error) {
	if p, ok := m.byName[name]; ok {
		return p, nil
	}
	return m.publisher, nil
}

type factHarness struct {
	relay *events.OutboxRelay
	// botRelay is the second consumer, present when there are bot routes.
	botRelay  *events.OutboxRelay
	publisher *recordingPublisher
	roomRepo  repository.RoomRepository
	eventRepo repository.RoomEventRepository
	outbox    repository.RoomOutboxRepository
}

func (s *RoomEventPublishedTestSuite) newHarness(
	ctx context.Context,
	svc *frame.Service,
) *factHarness {
	workMan := svc.WorkManager()
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)

	roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
	eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
	outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

	publisher := &recordingPublisher{}
	factPublisher := events.NewRoomEventFactPublisher(
		roomRepo, eventRepo, &stubQueueManager{publisher: publisher}, factQueueName, nil,
	)

	return &factHarness{
		relay:     events.NewOutboxRelay(outboxRepo, svc.EventsManager(), factPublisher),
		publisher: publisher,
		roomRepo:  roomRepo,
		eventRepo: eventRepo,
		outbox:    outboxRepo,
	}
}

// seedRoom creates a room, optionally carrying the group metadata key.
func (h *factHarness) seedRoom(ctx context.Context, t *testing.T, properties data.JSONMap) string {
	t.Helper()
	room := &models.Room{RoomType: models.RoomTypeGroup, Name: "group room", Properties: properties}
	room.GenID(ctx)
	require.NoError(t, h.roomRepo.Create(ctx, room))
	return room.GetID()
}

// seedEvent persists a room event plus its outbox row, exactly as the message
// business does, and returns the event id.
func (h *factHarness) seedEvent(
	ctx context.Context,
	t *testing.T,
	roomID string,
	payload *chatv1.Payload,
) string {
	t.Helper()
	return h.seedEventFrom(ctx, t, roomID, "", payload)
}

// seedEventFrom is seedEvent with the sender's profile on the outbox link.
func (h *factHarness) seedEventFrom(
	ctx context.Context,
	t *testing.T,
	roomID, profileID string,
	payload *chatv1.Payload,
) string {
	t.Helper()
	content, err := models.NewPayloadConverter().FromProto(payload)
	require.NoError(t, err)

	event := &models.RoomEvent{
		RoomID:    roomID,
		SenderID:  "sub-" + util.RandomAlphaNumericString(8),
		EventType: int32(chatv1.RoomEventType_ROOM_EVENT_TYPE_EVENT),
		Content:   content,
	}
	event.GenID(ctx)
	require.NoError(t, h.eventRepo.Create(ctx, event))

	link := &eventsv1.Link{
		EventId: event.GetID(),
		RoomId:  roomID,
		Source: &eventsv1.Subscription{
			SubscriptionId: event.SenderID,
			ContactLink:    &commonv1.ContactLink{ProfileId: profileID},
		},
		EventType: chatv1.RoomEventType_ROOM_EVENT_TYPE_EVENT,
		CreatedAt: timestamppb.New(time.Now()),
	}
	linkBytes, mErr := protojson.Marshal(link)
	require.NoError(t, mErr)

	row := &models.RoomOutbox{EventID: event.GetID(), RoomID: roomID, Payload: linkBytes}
	row.GenID(ctx)
	require.NoError(t, h.outbox.Create(ctx, row))

	return event.GetID()
}

func votePayload(motionID, choiceID string) *chatv1.Payload {
	return &chatv1.Payload{
		Type: chatv1.PayloadType_PAYLOAD_TYPE_VOTE,
		Data: &chatv1.Payload_Vote{Vote: &chatv1.VoteCast{MotionId: motionID, ChoiceId: choiceID}},
	}
}

func (s *RoomEventPublishedTestSuite) TestPublishesFactOnlyForMarkedRooms() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h := s.newHarness(ctx, svc)

		groupID := util.IDString()
		markedRoom := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: groupID})
		plainRoom := h.seedRoom(ctx, t, data.JSONMap{"unrelated": "value"})

		markedEventID := h.seedEvent(ctx, t, markedRoom, votePayload("motion-1", "yes"))
		h.seedEvent(ctx, t, plainRoom, votePayload("motion-2", "yes"))

		// An encrypted event on the marked room must never be projected.
		h.seedEvent(ctx, t, markedRoom, &chatv1.Payload{
			Type: chatv1.PayloadType_PAYLOAD_TYPE_ENCRYPTED,
			Data: &chatv1.Payload_Encrypted{Encrypted: &chatv1.EncryptedContent{
				Algorithm:  "megolm.v1",
				Ciphertext: []byte("opaque"),
			}},
		})

		require.NoError(t, h.relay.Drain(ctx))

		require.Len(t, h.publisher.published, 1, "only the marked, non-encrypted event is published")
		fact := h.publisher.published[0]
		require.Equal(t, markedEventID, fact.EventID)
		require.Equal(t, markedRoom, fact.RoomID)
		require.Equal(t, groupID, fact.GroupID)
		require.Equal(t, "PAYLOAD_TYPE_VOTE", fact.PayloadType)
		require.Equal(t, "ROOM_EVENT_TYPE_EVENT", fact.RoomEventType)
		require.NotEmpty(t, fact.SubscriptionID)
		require.NotEmpty(t, fact.SentAt)
		require.NotEmpty(t, fact.PublishedAt)
		require.NotNil(t, fact.Vote)
		require.Equal(t, "motion-1", fact.Vote.MotionID)
		require.Equal(t, "yes", fact.Vote.ChoiceID)

		// Nothing that could be read as authorization travels with the fact.
		raw, mErr := json.Marshal(fact)
		require.NoError(t, mErr)
		body := map[string]any{}
		require.NoError(t, json.Unmarshal(raw, &body))
		for _, forbidden := range []string{"role", "roles", "token", "claims", "permission", "permissions", "signature", "approved"} {
			require.NotContains(t, body, forbidden)
		}
	})
}

func (s *RoomEventPublishedTestSuite) TestFactPublishedExactlyOnceUnderRedelivery() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h := s.newHarness(ctx, svc)

		room := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: util.IDString()})
		eventID := h.seedEvent(ctx, t, room, votePayload("motion-3", "no"))

		// Drain repeatedly: the outbox row is dispatched once, so the fact is
		// published once no matter how often the relay runs.
		require.NoError(t, h.relay.Drain(ctx))
		require.NoError(t, h.relay.Drain(ctx))
		require.NoError(t, h.relay.Drain(ctx))

		require.Len(t, h.publisher.published, 1)
		require.Equal(t, eventID, h.publisher.published[0].EventID)

		pending, err := h.outbox.ListPending(ctx, time.Now().Add(time.Hour), 100)
		require.NoError(t, err)
		for _, row := range pending {
			require.NotEqual(t, eventID, row.EventID, "row should be dispatched")
		}
	})
}

func (s *RoomEventPublishedTestSuite) TestRoomChangeAndFormFactsCarryDraftFields() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h := s.newHarness(ctx, svc)

		room := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: "grp-1"})

		h.seedEvent(ctx, t, room, &chatv1.Payload{
			Type: chatv1.PayloadType_PAYLOAD_TYPE_ROOM_CHANGE,
			Data: &chatv1.Payload_RoomChange{RoomChange: &chatv1.RoomChangeContent{
				Action:                chatv1.RoomChangeAction_ROOM_CHANGE_ACTION_MEMBER_REMOVED,
				ActorSubscriptionId:   "actor-sub",
				TargetSubscriptionIds: []string{"target-sub"},
			}},
		})
		h.seedEvent(ctx, t, room, &chatv1.Payload{
			Type: chatv1.PayloadType_PAYLOAD_TYPE_FORM_SUBMISSION_RESULT,
			Data: &chatv1.Payload_FormSubmissionResult{
				FormSubmissionResult: &chatv1.FormSubmissionResultContent{
					FormInstanceId: "form-1",
					SchemaId:       "loan-request",
					SchemaVersion:  2,
					SourceEventId:  "source-1",
					State:          chatv1.FormMessageState_FORM_MESSAGE_STATE_SUBMITTED,
				},
			},
		})

		require.NoError(t, h.relay.Drain(ctx))
		require.Len(t, h.publisher.published, 2)

		byType := map[string]*events.RoomEventPublishedFact{}
		for _, fact := range h.publisher.published {
			byType[fact.PayloadType] = fact
		}

		roomChange := byType["PAYLOAD_TYPE_ROOM_CHANGE"]
		require.NotNil(t, roomChange)
		require.NotNil(t, roomChange.RoomChange)
		require.Equal(t, "ROOM_CHANGE_ACTION_MEMBER_REMOVED", roomChange.RoomChange.Action)
		require.Equal(t, []string{"target-sub"}, roomChange.RoomChange.TargetSubscriptionIDs)

		form := byType["PAYLOAD_TYPE_FORM_SUBMISSION_RESULT"]
		require.NotNil(t, form)
		require.NotNil(t, form.FormSubmissionResult)
		require.Equal(t, "form-1", form.FormSubmissionResult.FormInstanceID)
		require.Equal(t, "source-1", form.FormSubmissionResult.SourceEventID)
	})
}

const (
	botOwner  = "9bsv0s0hijjg02z5lbjg"
	botPerson = "9bsv0s0hijjg02qk7l1g"
)

// drainAll runs one pass of every relay: delivery, then the bot relay.
func (h *factHarness) drainAll(ctx context.Context, t *testing.T) {
	t.Helper()
	require.NoError(t, h.relay.Drain(ctx))
	if h.botRelay != nil {
		require.NoError(t, h.botRelay.Drain(ctx))
	}
}

// newBotHarness routes bot-room facts for botOwner to their own recorder,
// apart from the group-fact recorder.
func (s *RoomEventPublishedTestSuite) newBotHarness(
	ctx context.Context,
	svc *frame.Service,
	routes map[string]string,
) (*factHarness, *recordingPublisher) {
	workMan := svc.WorkManager()
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
	eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
	outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

	groupQueue, botQueue := &recordingPublisher{}, &recordingPublisher{}
	qm := &stubQueueManager{
		publisher: groupQueue,
		byName:    map[string]*recordingPublisher{"bot.room." + botOwner: botQueue},
	}
	factPublisher := events.NewRoomEventFactPublisher(roomRepo, eventRepo, qm, factQueueName, routes)
	relay := events.NewOutboxRelay(outboxRepo, svc.EventsManager(), factPublisher)
	return &factHarness{
		relay:     relay,
		botRelay:  relay.BotRelay(),
		publisher: groupQueue,
		roomRepo:  roomRepo,
		eventRepo: eventRepo,
		outbox:    outboxRepo,
	}, botQueue
}

const (
	botTenant    = "tenant-overdo"
	botPartition = "partition-overdo"
)

func (h *factHarness) seedBotRoom(ctx context.Context, t *testing.T, owner, person string) string {
	t.Helper()
	return h.seedBotRoomIn(ctx, t, owner, person, botTenant, botPartition)
}

func (h *factHarness) seedBotRoomIn(
	ctx context.Context, t *testing.T, owner, person, tenant, partition string,
) string {
	t.Helper()
	room := &models.Room{RoomType: models.RoomTypeBot, Name: "Overdo", DirectKey: models.BotKey(owner, person)}
	room.TenantID, room.PartitionID = tenant, partition
	room.GenID(ctx)
	require.NoError(t, h.roomRepo.Create(ctx, room))
	return room.GetID()
}

func textPayload(text string) *chatv1.Payload {
	return &chatv1.Payload{
		Type: chatv1.PayloadType_PAYLOAD_TYPE_TEXT,
		Data: &chatv1.Payload_Text{Text: &chatv1.TextContent{Body: text}},
	}
}

func (s *RoomEventPublishedTestSuite) TestBotRoomTextIsRoutedToOwner() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		room := h.seedBotRoom(ctx, t, botOwner, botPerson)
		eventID := h.seedEventFrom(ctx, t, room, botPerson, textPayload("run 5k tomorrow"))
		h.drainAll(ctx, t)

		require.Empty(t, h.publisher.published, "nothing goes to the group fact queue")
		require.Len(t, bot.published, 1)
		fact := bot.published[0]
		require.Equal(t, eventID, fact.EventID)
		require.Equal(t, room, fact.RoomID)
		require.Equal(t, botPerson, fact.ProfileID)
		require.Equal(t, "PAYLOAD_TYPE_TEXT", fact.PayloadType)
		require.Contains(t, string(fact.Payload), "run 5k tomorrow")
	})
}

// A bot-room fact is published with claims carrying only the room's own tenant and
// partition, so the consumer can act in the app's tenancy. No role, subject or profile
// is added: in Frame an internal role in queue headers switches off tenant isolation.
func (s *RoomEventPublishedTestSuite) TestBotRoomFactCarriesRoomTenancyOnly() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		room := h.seedBotRoomIn(ctx, t, botOwner, botPerson, "tenant-a", "partition-a")
		h.seedEventFrom(ctx, t, room, botPerson, textPayload("hello"))
		h.drainAll(ctx, t)

		require.Len(t, bot.claimMeta, 1)
		meta := bot.claimMeta[0]
		require.NotNil(t, meta, "the publish context carries claims")
		require.Equal(t, "tenant-a", meta["tenant_id"])
		require.Equal(t, "partition-a", meta["partition_id"])
		for _, key := range []string{"roles", "sub", "profile_id", "access_id", "contact_id", "device_id", "partition_ids"} {
			require.Empty(t, meta[key], key)
		}
	})
}

func (s *RoomEventPublishedTestSuite) TestGroupFactCarriesNoClaims() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, _ := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		room := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: "group-1"})
		h.seedEvent(ctx, t, room, votePayload("m", "yes"))
		h.drainAll(ctx, t)

		require.Len(t, h.publisher.published, 1)
		require.Equal(t, []map[string]string{nil}, h.publisher.claimMeta)
	})
}

func (s *RoomEventPublishedTestSuite) TestBotRoomWithoutTenancyIsSkipped() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		noTenant := h.seedBotRoomIn(ctx, t, botOwner, botPerson, "", "partition-a")
		h.seedEventFrom(ctx, t, noTenant, botPerson, textPayload("one"))
		otherPerson := "9bsv0s0hijjg02zzzzzz"
		noPartition := h.seedBotRoomIn(ctx, t, botOwner, otherPerson, "tenant-a", "")
		h.seedEventFrom(ctx, t, noPartition, otherPerson, textPayload("two"))
		ok := h.seedBotRoomIn(ctx, t, botOwner, "9bsv0s0hijjg02yyyyyy", "tenant-a", "partition-a")
		h.seedEventFrom(ctx, t, ok, "9bsv0s0hijjg02yyyyyy", textPayload("three"))

		h.drainAll(ctx, t) // a room without tenancy does not block the relay
		require.Len(t, bot.published, 1)
		require.Equal(t, ok, bot.published[0].RoomID)
	})
}

func (s *RoomEventPublishedTestSuite) TestBotOwnersOwnPostIsNotRouted() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		room := h.seedBotRoom(ctx, t, botOwner, botPerson)
		h.seedEventFrom(ctx, t, room, botOwner, textPayload("what did you get done?"))
		h.drainAll(ctx, t)

		require.Empty(t, bot.published)
		require.Empty(t, h.publisher.published)
	})
}

func (s *RoomEventPublishedTestSuite) TestBotRoomWithoutRouteIsSilent() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		otherOwner := "9bsv0s0hijjg02k5lbjh"
		room := h.seedBotRoom(ctx, t, otherOwner, botPerson)
		h.seedEventFrom(ctx, t, room, botPerson, textPayload("hello"))
		h.drainAll(ctx, t)

		require.Empty(t, bot.published)
		require.Empty(t, h.publisher.published)
	})
}

func (s *RoomEventPublishedTestSuite) TestEncryptedBotMessageIsSkipped() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		room := h.seedBotRoom(ctx, t, botOwner, botPerson)
		h.seedEventFrom(ctx, t, room, botPerson, &chatv1.Payload{
			Type: chatv1.PayloadType_PAYLOAD_TYPE_ENCRYPTED,
			Data: &chatv1.Payload_Encrypted{Encrypted: &chatv1.EncryptedContent{
				Algorithm: "megolm.v1", Ciphertext: []byte("opaque"),
			}},
		})
		h.drainAll(ctx, t)

		require.Empty(t, bot.published)
	})
}

func (s *RoomEventPublishedTestSuite) TestGroupRoomBehaviourUnchanged() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		h, bot := s.newBotHarness(ctx, svc, map[string]string{botOwner: "mem://bot.room"})

		groupID := util.IDString()
		group := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: groupID})
		plain := h.seedRoom(ctx, t, data.JSONMap{})
		eventID := h.seedEventFrom(ctx, t, group, botPerson, votePayload("m", "yes"))
		h.seedEventFrom(ctx, t, plain, botPerson, textPayload("not a bot room"))
		h.drainAll(ctx, t)

		require.Empty(t, bot.published)
		require.Len(t, h.publisher.published, 1)
		require.Equal(t, eventID, h.publisher.published[0].EventID)
		require.Equal(t, groupID, h.publisher.published[0].GroupID)
	})
}
