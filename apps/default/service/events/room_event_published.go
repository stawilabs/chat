package events

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/pitabwire/frame/v3/data"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
)

const (
	// RoomEventPublishedFactName is the durable fact emitted for a room that
	// opted in through room metadata. Consumers treat it as a signal only: it
	// carries no roles, claims, tokens or approvals, so nothing in it can
	// authorize a financial action.
	RoomEventPublishedFactName = "chat.room.event.published"

	// GroupMetadataKey is the room metadata key that opts a room into the
	// fact. A room without it publishes nothing.
	GroupMetadataKey = "stawi.group_id"

	// maxFactPayloadBytes caps the verbatim payload carried by a fact. A
	// larger payload (a full form schema, say) is dropped and flagged rather
	// than pushed through the queue; the consumer only ever needs the
	// summarised blocks below.
	maxFactPayloadBytes = 64 * 1024
)

// RoomEventPublishedFact is the JSON body of chat.room.event.published.
//
// It describes one durable, non-encrypted room event: who sent it (the room
// subscription and profile that chat authenticated), what kind of payload it
// was, and when. It deliberately carries no role, permission, claim, token or
// signature — a consumer can render or draft from it, never authorize.
type RoomEventPublishedFact struct {
	EventID        string `json:"event_id"`
	RoomID         string `json:"room_id"`
	GroupID        string `json:"group_id"`
	SubscriptionID string `json:"subscription_id"`
	ProfileID      string `json:"profile_id,omitempty"`
	ParentID       string `json:"parent_id,omitempty"`
	RoomEventType  string `json:"room_event_type"`
	PayloadType    string `json:"payload_type"`
	SentAt         string `json:"sent_at"`
	PublishedAt    string `json:"published_at"`

	// Summarised payloads, in the shape consumers match on.
	Vote                 *VoteFact                 `json:"vote,omitempty"`
	RoomChange           *RoomChangeFact           `json:"room_change,omitempty"`
	FormSubmissionResult *FormSubmissionResultFact `json:"form_submission_result,omitempty"`

	// Payload is the verbatim event payload in protojson form, omitted when
	// it exceeds maxFactPayloadBytes.
	Payload          json.RawMessage `json:"payload,omitempty"`
	PayloadTruncated bool            `json:"payload_truncated,omitempty"`
}

// VoteFact is a vote expressed in chat. It is not a vote: a vote counts only
// when signed on the member's device against the owning service.
type VoteFact struct {
	MotionID string `json:"motion_id"`
	ChoiceID string `json:"choice_id"`
}

// RoomChangeFact is a membership or room change.
type RoomChangeFact struct {
	Action                string   `json:"action"`
	ActorSubscriptionID   string   `json:"actor_subscription_id,omitempty"`
	TargetSubscriptionIDs []string `json:"target_subscription_ids,omitempty"`
}

// FormSubmissionResultFact is a form submitted in chat.
type FormSubmissionResultFact struct {
	FormInstanceID string `json:"form_instance_id"`
	SchemaID       string `json:"schema_id,omitempty"`
	SchemaVersion  int32  `json:"schema_version,omitempty"`
	SourceEventID  string `json:"source_event_id,omitempty"`
	State          string `json:"state,omitempty"`
}

// RoomEventFactPublisher publishes RoomEventPublishedFact for rooms that
// opted in via GroupMetadataKey. It is driven by the outbox relay, so a fact
// inherits the relay's ordering and at-least-once delivery: one fact per
// outbox row, in outbox order, never for an event the pipeline did not
// deliver.
type RoomEventFactPublisher struct {
	roomRepo         repository.RoomRepository
	eventRepo        repository.RoomEventRepository
	payloadConverter *models.PayloadConverter
	queueMan         queue.Manager
	queueName        string

	topicOnce sync.Once
	topic     queue.Publisher
	topicErr  error

	// botRoutes is keyed by bot owner profile id; fixed at construction.
	botRoutes map[string]*botRoute

	now func() time.Time
}

// botRoute is the queue a bot owner's room messages are forwarded to. Its
// publisher is resolved on first use.
type botRoute struct {
	queueName string
	once      sync.Once
	topic     queue.Publisher
	err       error
}

func (r *botRoute) publisher(queueMan queue.Manager) (queue.Publisher, error) {
	r.once.Do(func() { r.topic, r.err = queueMan.GetPublisher(r.queueName) })
	return r.topic, r.err
}

// BotRoomQueueName is the queue a bot owner's room messages are published to.
func BotRoomQueueName(owner string) string { return "bot.room." + owner }

// NewRoomEventFactPublisher builds the publisher. An empty queueName disables
// the group-room facts; botRoutes (owner profile id -> queue URI, registered
// by the caller under BotRoomQueueName) forward bot-room messages to their
// owner. With neither, nothing is published.
func NewRoomEventFactPublisher(
	roomRepo repository.RoomRepository,
	eventRepo repository.RoomEventRepository,
	queueMan queue.Manager,
	queueName string,
	botRoutes map[string]string,
) *RoomEventFactPublisher {
	routes := make(map[string]*botRoute, len(botRoutes))
	for owner := range botRoutes {
		routes[owner] = &botRoute{queueName: BotRoomQueueName(owner)}
	}
	return &RoomEventFactPublisher{
		botRoutes:        routes,
		roomRepo:         roomRepo,
		eventRepo:        eventRepo,
		payloadConverter: models.NewPayloadConverter(),
		queueMan:         queueMan,
		queueName:        queueName,
		now:              time.Now,
	}
}

func (p *RoomEventFactPublisher) getTopic() (queue.Publisher, error) {
	p.topicOnce.Do(func() {
		p.topic, p.topicErr = p.queueMan.GetPublisher(p.queueName)
	})
	return p.topic, p.topicErr
}

// Enabled reports whether facts are published at all.
func (p *RoomEventFactPublisher) Enabled() bool {
	return p != nil && p.queueMan != nil && (p.queueName != "" || len(p.botRoutes) > 0)
}

// Publish emits the fact for one delivered outbox row. It returns nil without
// publishing when the event is ephemeral, when the room did not opt in, or
// when the payload is encrypted — chat never decrypts, so an encrypted event
// is never projected.
func (p *RoomEventFactPublisher) Publish(ctx context.Context, link *eventsv1.Link) error {
	if !p.Enabled() {
		return nil
	}
	if isEphemeralRoomEvent(link.GetEventType()) {
		return nil
	}

	room, err := p.roomRepo.GetByID(ctx, link.GetRoomId())
	if data.ErrorIsNoRows(err) {
		// The room is gone: there is no group to publish to, now or later.
		return nil
	}
	if err != nil {
		return err
	}

	groupID, route := "", (*botRoute)(nil)
	if p.queueName != "" {
		groupID = groupIDFromProperties(room)
	}
	if groupID == "" {
		// A group room keeps its fact; only otherwise may it be a bot room.
		route = p.botRouteFor(room, link)
		if route == nil {
			return nil
		}
	}

	event, err := p.eventRepo.GetByID(ctx, link.GetEventId())
	if data.ErrorIsNoRows(err) {
		// The event was rolled back after the outbox row was written.
		return nil
	}
	if err != nil {
		return err
	}
	payload, err := p.payloadConverter.ToProto(event.Content)
	if err != nil {
		return err
	}
	if payload.GetType() == chatv1.PayloadType_PAYLOAD_TYPE_ENCRYPTED || payload.GetEncrypted() != nil {
		return nil
	}

	if route != nil {
		// The relay has no claims of its own. Publish under the room's tenancy so the
		// consumer knows which app the message came from; nothing else (no roles,
		// subject or profile) is added, since an internal role in queue headers
		// switches off tenant isolation in Frame.
		if room.TenantID == "" || room.PartitionID == "" {
			util.Log(ctx).WithField("room_id", room.GetID()).
				Error("bot room has no tenant or partition, not publishing its message")
			return nil
		}
		claims := &security.AuthenticationClaims{TenantID: room.TenantID, PartitionID: room.PartitionID}
		topic, tErr := route.publisher(p.queueMan)
		if tErr != nil {
			return tErr
		}
		return topic.Publish(claims.ClaimsToContext(ctx), p.buildFact(link, "", payload),
			map[string]string{frevents.EventHeaderName: RoomEventPublishedFactName})
	}

	topic, err := p.getTopic()
	if err != nil {
		return err
	}
	return topic.Publish(ctx, p.buildFact(link, groupID, payload),
		map[string]string{frevents.EventHeaderName: RoomEventPublishedFactName})
}

// botRouteFor returns the owner's route when the event is a person's message
// in a bot room that has one. The bot's own posts, and anything not sent by
// the room's person, are not routed back.
func (p *RoomEventFactPublisher) botRouteFor(room *models.Room, link *eventsv1.Link) *botRoute {
	if len(p.botRoutes) == 0 || room.RoomType != models.RoomTypeBot {
		return nil
	}
	owner, person, ok := parseBotKey(room.DirectKey)
	if !ok {
		return nil
	}
	route := p.botRoutes[owner]
	if route == nil || link.GetSource().GetContactLink().GetProfileId() != person {
		return nil
	}
	return route
}

// parseBotKey splits models.BotKey(owner, person).
func parseBotKey(key string) (string, string, bool) {
	rest, isBot := strings.CutPrefix(key, "bot:")
	if !isBot {
		return "", "", false
	}
	owner, person, ok := strings.Cut(rest, ":")
	return owner, person, ok && owner != "" && person != ""
}

// groupIDFromProperties reads GroupMetadataKey from room metadata, accepting
// both the flat key ("stawi.group_id") and the nested form
// ({"stawi": {"group_id": ...}}) a client may have written.
func groupIDFromProperties(room *models.Room) string {
	if room == nil || room.Properties == nil {
		return ""
	}
	if value, ok := room.Properties[GroupMetadataKey].(string); ok {
		return value
	}
	nested, ok := room.Properties["stawi"].(map[string]any)
	if !ok {
		return ""
	}
	value, _ := nested["group_id"].(string)
	return value
}

func (p *RoomEventFactPublisher) buildFact(
	link *eventsv1.Link,
	groupID string,
	payload *chatv1.Payload,
) *RoomEventPublishedFact {
	fact := &RoomEventPublishedFact{
		EventID:        link.GetEventId(),
		RoomID:         link.GetRoomId(),
		GroupID:        groupID,
		SubscriptionID: link.GetSource().GetSubscriptionId(),
		ProfileID:      link.GetSource().GetContactLink().GetProfileId(),
		ParentID:       link.GetParentId(),
		RoomEventType:  link.GetEventType().String(),
		PayloadType:    payload.GetType().String(),
		SentAt:         link.GetCreatedAt().AsTime().UTC().Format(time.RFC3339Nano),
		PublishedAt:    p.now().UTC().Format(time.RFC3339Nano),
	}

	switch {
	case payload.GetVote() != nil:
		fact.Vote = &VoteFact{
			MotionID: payload.GetVote().GetMotionId(),
			ChoiceID: payload.GetVote().GetChoiceId(),
		}
	case payload.GetRoomChange() != nil:
		fact.RoomChange = &RoomChangeFact{
			Action:                payload.GetRoomChange().GetAction().String(),
			ActorSubscriptionID:   payload.GetRoomChange().GetActorSubscriptionId(),
			TargetSubscriptionIDs: payload.GetRoomChange().GetTargetSubscriptionIds(),
		}
	case payload.GetFormSubmissionResult() != nil:
		result := payload.GetFormSubmissionResult()
		fact.FormSubmissionResult = &FormSubmissionResultFact{
			FormInstanceID: result.GetFormInstanceId(),
			SchemaID:       result.GetSchemaId(),
			SchemaVersion:  result.GetSchemaVersion(),
			SourceEventID:  result.GetSourceEventId(),
			State:          result.GetState().String(),
		}
	}

	if raw, mErr := protojson.Marshal(payload); mErr == nil && len(raw) <= maxFactPayloadBytes {
		fact.Payload = raw
	} else {
		fact.PayloadTruncated = true
	}

	return fact
}
