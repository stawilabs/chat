package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/nats-io/nats.go"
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

	// botPublishTimeout bounds opening a bot route and publishing to it, each. The
	// queue publisher cannot carry the bound itself: Frame's publisher takes no
	// per-publisher timeout, and a JetStream publish waits five seconds by
	// default, per message. A dead route must cost a relay pass about a second,
	// not five seconds per row.
	botPublishTimeout = time.Second

	// maxBotFactBytes caps the whole serialized bot fact, well below a queue's
	// own limit (NATS defaults to 1 MiB). buildFact bounds the payload but not
	// ids a client chooses (motion, choice, form, target and parent ids), so
	// without this one crafted message could never be published.
	maxBotFactBytes = 128 * 1024
)

// RowRejectedError says a message can never be published: it is the row's own
// permanent failure, not the route's, and it never touches a route's state.
type RowRejectedError struct {
	Size   int
	Reason string
}

func (e *RowRejectedError) Error() string {
	return fmt.Sprintf("bot message cannot be published: %s (%d bytes)", e.Reason, e.Size)
}

// aboutTheMessage reports errors that say the message itself is refused (too
// large, malformed, not serializable), as opposed to the route being
// unreachable. The natspubsub driver wraps what the NATS client returns into
// its own error type with no Unwrap, so errors.Is cannot see nats.ErrMaxPayload
// through it; only its text survives, and that is what is compared. The size
// cap above is the main defence; this catches a server whose max_payload is
// set below it. gocloud's ResourceExhausted is not used: it also covers
// connection and subscription limits, which are the route's.
func aboutTheMessage(err error) bool {
	var unsupportedValue *json.UnsupportedValueError
	var unsupportedType *json.UnsupportedTypeError
	var marshaler *json.MarshalerError
	if errors.As(err, &unsupportedValue) || errors.As(err, &unsupportedType) || errors.As(err, &marshaler) {
		return true
	}
	text := err.Error()
	for _, refusal := range []error{nats.ErrMaxPayload, nats.ErrInvalidMsg, nats.ErrBadHeaderMsg} {
		if errors.Is(err, refusal) || strings.Contains(text, refusal.Error()) {
			return true
		}
	}
	return false
}

// RouteDownError says a bot route could not take a message: it could not be
// opened, the publish failed or timed out, or the route is being left alone
// after a failure in the same pass (Cause is then nil). It is the route's
// fault, never the row's, so it does not count as an attempt on the row.
type RouteDownError struct {
	Owner string
	Queue string
	Cause error
}

func (e *RouteDownError) Error() string {
	if e.Cause == nil {
		return fmt.Sprintf("bot route %s (%s) is unavailable", e.Owner, e.Queue)
	}
	return fmt.Sprintf("bot route %s (%s): %v", e.Owner, e.Queue, e.Cause)
}

func (e *RouteDownError) Unwrap() error { return e.Cause }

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
	owner     string
	queueName string
	uri       string
	opened    atomic.Pointer[queue.Publisher]
}

// open returns the route's publisher, opening it on first use. A failure is not
// remembered: the next call tries again. The manager's AddPublisher stores a
// publisher only when its Init succeeded (Frame v3.0.8 queue/manager.go), so a
// failed open leaves nothing behind; a publisher left stored but uninitialised
// (the manager was not initialised yet) is initialised here.
func (r *botRoute) open(ctx context.Context, queueMan queue.Manager) (queue.Publisher, error) {
	if pub := r.opened.Load(); pub != nil {
		return *pub, nil
	}
	pub, err := queueMan.GetPublisher(r.queueName)
	if err != nil {
		if addErr := queueMan.AddPublisher(ctx, r.queueName, r.uri); addErr != nil {
			return nil, addErr
		}
		if pub, err = queueMan.GetPublisher(r.queueName); err != nil {
			return nil, err
		}
	}
	if !pub.Initiated() {
		if initErr := pub.Init(ctx); initErr != nil {
			return nil, initErr
		}
	}
	r.opened.Store(&pub)
	return pub, nil
}

// BotRoomQueueName is the queue a bot owner's room messages are published to.
func BotRoomQueueName(owner string) string { return "bot.room." + owner }

// NewRoomEventFactPublisher builds the publisher. An empty queueName disables
// the group-room facts; botRoutes (owner profile id -> queue URI) forward
// bot-room messages to their owner, each through a publisher named
// BotRoomQueueName(owner) that is opened on first use. With neither, nothing
// is published.
func NewRoomEventFactPublisher(
	roomRepo repository.RoomRepository,
	eventRepo repository.RoomEventRepository,
	queueMan queue.Manager,
	queueName string,
	botRoutes map[string]string,
) *RoomEventFactPublisher {
	routes := make(map[string]*botRoute, len(botRoutes))
	for owner, uri := range botRoutes {
		routes[owner] = &botRoute{owner: owner, queueName: BotRoomQueueName(owner), uri: uri}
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

// HasBotRoutes reports whether bot-room messages are forwarded at all.
func (p *RoomEventFactPublisher) HasBotRoutes() bool {
	return p != nil && p.queueMan != nil && len(p.botRoutes) > 0
}

// publishMode shapes one Publish. The zero value is the plain behaviour.
type publishMode struct {
	// handOffBot stops before a bot-room message is published and reports it,
	// so the delivery relay never waits on a bot route.
	handOffBot bool
	// routeDown, when set, is asked before a bot route is used; true skips it.
	routeDown func(owner string) bool
	// routeOK, when set, is told after a message reached a bot route.
	routeOK func(owner string)
}

// Publish emits the fact for one delivered outbox row. It returns nil without
// publishing when the event is ephemeral, when the room did not opt in, or
// when the payload is encrypted — chat never decrypts, so an encrypted event
// is never projected. A bot route that is down yields a *RouteDownError.
func (p *RoomEventFactPublisher) Publish(ctx context.Context, link *eventsv1.Link) error {
	_, err := p.publish(ctx, link, publishMode{})
	return err
}

// PublishUnlessBot is Publish for the delivery relay: a message for a bot route
// is not published but reported as handedOff, for the bot relay to publish.
func (p *RoomEventFactPublisher) PublishUnlessBot(ctx context.Context, link *eventsv1.Link) (bool, error) {
	return p.publish(ctx, link, publishMode{handOffBot: true})
}

// PublishWithGate is Publish for the bot relay; routeDown(owner) true leaves
// that route alone and returns a *RouteDownError without trying it, and
// routeOK(owner) is called once a message has reached a route.
func (p *RoomEventFactPublisher) PublishWithGate(
	ctx context.Context, link *eventsv1.Link, routeDown func(owner string) bool, routeOK func(owner string),
) error {
	_, err := p.publish(ctx, link, publishMode{routeDown: routeDown, routeOK: routeOK})
	return err
}

func (p *RoomEventFactPublisher) publish(
	ctx context.Context, link *eventsv1.Link, mode publishMode,
) (bool, error) {
	if !p.Enabled() {
		return false, nil
	}
	if isEphemeralRoomEvent(link.GetEventType()) {
		return false, nil
	}

	room, err := p.roomRepo.GetByID(ctx, link.GetRoomId())
	if data.ErrorIsNoRows(err) {
		// The room is gone: there is no group to publish to, now or later.
		return false, nil
	}
	if err != nil {
		return false, err
	}

	groupID, route := "", (*botRoute)(nil)
	if p.queueName != "" {
		groupID = groupIDFromProperties(room)
	}
	if groupID == "" {
		// A group room keeps its fact; only otherwise may it be a bot room.
		route = p.botRouteFor(ctx, room, link)
		if route == nil {
			return false, nil
		}
		if mode.handOffBot {
			return true, nil
		}
		if mode.routeDown != nil && mode.routeDown(route.owner) {
			return false, &RouteDownError{Owner: route.owner, Queue: route.queueName}
		}
	}

	payload, err := p.loadPayload(ctx, link)
	if err != nil || payload == nil {
		return false, err
	}

	if route != nil {
		return false, p.publishBotFact(ctx, room, route, link, payload, mode)
	}

	topic, err := p.getTopic()
	if err != nil {
		return false, err
	}
	return false, topic.Publish(ctx, p.buildFact(link, groupID, payload),
		map[string]string{frevents.EventHeaderName: RoomEventPublishedFactName})
}

// loadPayload returns the event's payload, or nil when there is nothing to
// publish: the event was rolled back, or its payload is encrypted.
func (p *RoomEventFactPublisher) loadPayload(ctx context.Context, link *eventsv1.Link) (*chatv1.Payload, error) {
	event, err := p.eventRepo.GetByID(ctx, link.GetEventId())
	if data.ErrorIsNoRows(err) {
		// The event was rolled back after the outbox row was written.
		return nil, nil //nolint:nilnil // nothing to publish is not an error
	}
	if err != nil {
		return nil, err
	}
	payload, err := p.payloadConverter.ToProto(event.Content)
	if err != nil {
		return nil, err
	}
	if payload.GetType() == chatv1.PayloadType_PAYLOAD_TYPE_ENCRYPTED || payload.GetEncrypted() != nil {
		return nil, nil //nolint:nilnil // chat never decrypts, so it never projects
	}
	return payload, nil
}

// publishBotFact publishes a person's bot-room message to its owner's route.
func (p *RoomEventFactPublisher) publishBotFact(
	ctx context.Context,
	room *models.Room,
	route *botRoute,
	link *eventsv1.Link,
	payload *chatv1.Payload,
	mode publishMode,
) error {
	// The relay has no claims of its own. Publish under the room's tenancy so the
	// consumer knows which app the message came from; nothing else (no roles,
	// subject or profile) is added, since an internal role in queue headers
	// switches off tenant isolation in Frame.
	if room.TenantID == "" || room.PartitionID == "" {
		util.Log(ctx).WithFields(map[string]any{
			logFieldRoomID:  room.GetID(),
			logFieldEventID: link.GetEventId(),
			logFieldOwner:   route.owner,
		}).Error("bot room has no tenant or partition, not publishing its message")
		return nil
	}
	fact := p.buildFact(link, "", payload)
	raw, mErr := json.Marshal(fact)
	if mErr != nil {
		return &RowRejectedError{Reason: "not serializable"}
	}
	if len(raw) > maxBotFactBytes {
		return &RowRejectedError{Size: len(raw), Reason: "larger than the limit of " + strconv.Itoa(maxBotFactBytes)}
	}
	claims := &security.AuthenticationClaims{TenantID: room.TenantID, PartitionID: room.PartitionID}
	if err := p.publishToRoute(claims.ClaimsToContext(ctx), route, fact); err != nil {
		return err
	}
	if mode.routeOK != nil {
		mode.routeOK(route.owner)
	}
	return nil
}

// publishToRoute opens the route if needed and publishes the fact, each within
// botPublishTimeout. Any failure is a *RouteDownError. The work runs apart from
// the caller so a driver that ignores its context still cannot hold the relay
// pass past the deadline; if it finishes late the message may be published and
// then retried, which at-least-once delivery already allows.
func (p *RoomEventFactPublisher) publishToRoute(
	ctx context.Context, route *botRoute, fact *RoomEventPublishedFact,
) error {
	topic, err := withDeadline(ctx, func(ctx context.Context) (queue.Publisher, error) {
		return route.open(ctx, p.queueMan)
	})
	if err != nil {
		return &RouteDownError{Owner: route.owner, Queue: route.queueName, Cause: err}
	}
	_, err = withDeadline(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, topic.Publish(ctx, fact,
			map[string]string{frevents.EventHeaderName: RoomEventPublishedFactName})
	})
	if err != nil {
		if aboutTheMessage(err) {
			// The route took the connection but refused this message.
			return fmt.Errorf("bot route %s refused the message: %w", route.owner, err)
		}
		return &RouteDownError{Owner: route.owner, Queue: route.queueName, Cause: err}
	}
	return nil
}

func withDeadline[T any](ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, botPublishTimeout)
	defer cancel()
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := fn(ctx)
		done <- result{value, err}
	}()
	select {
	case res := <-done:
		return res.value, res.err
	case <-ctx.Done():
		var zero T
		return zero, errors.New("timed out after " + botPublishTimeout.String())
	}
}

// botRouteFor returns the owner's route when the event is a person's message
// in a bot room that has one. The bot's own posts, and anything not sent by
// the room's person, are not routed back.
func (p *RoomEventFactPublisher) botRouteFor(ctx context.Context, room *models.Room, link *eventsv1.Link) *botRoute {
	if len(p.botRoutes) == 0 || room.RoomType != models.RoomTypeBot {
		return nil
	}
	owner, person, ok := parseBotKey(room.DirectKey)
	if !ok || link.GetSource().GetContactLink().GetProfileId() != person {
		return nil
	}
	route := p.botRoutes[owner]
	if route == nil {
		util.Log(ctx).WithFields(map[string]any{"room_id": room.GetID(), "owner": owner}).
			Debug("bot room has no route, message not forwarded")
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
