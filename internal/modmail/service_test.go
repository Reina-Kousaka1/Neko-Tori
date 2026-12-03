package modmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type memoryStore struct {
	mu              sync.Mutex
	values          map[string][]byte
	keys            map[string][]byte
	sessions        map[string]nekodbv1.ModmailSession
	sessionRequests map[string]string
	transcripts     map[string]nekodbv1.ModmailTranscriptEntry
	transcriptKeys  map[string]string
	transcriptErr   error
	maintenanceErr  error
	deliveries      map[string]nekodbv1.ModmailDeliveryItem
	deliveryOrder   []string
}

type concurrentReadBarrier struct {
	Store
	mu       sync.Mutex
	arrivals int
	release  chan struct{}
}

func (s *concurrentReadBarrier) Get(ctx context.Context, key string) ([]byte, bool, error) {
	value, found, err := s.Store.Get(ctx, key)
	if strings.HasPrefix(key, deliveryKeyPrefix) || strings.HasPrefix(key, replyKeyPrefix) {
		s.mu.Lock()
		s.arrivals++
		if s.arrivals == 2 {
			close(s.release)
		}
		s.mu.Unlock()
		<-s.release
	}
	return value, found, err
}

func newMemoryStore() *memoryStore {
	return &memoryStore{values: map[string][]byte{}, keys: map[string][]byte{}, sessions: map[string]nekodbv1.ModmailSession{},
		sessionRequests: map[string]string{}, transcripts: map[string]nekodbv1.ModmailTranscriptEntry{}, transcriptKeys: map[string]string{},
		deliveries: map[string]nekodbv1.ModmailDeliveryItem{}}
}
func (s *memoryStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	return append([]byte(nil), value...), ok, nil
}
func (s *memoryStore) Put(_ context.Context, key string, value []byte, idempotencyKey string) (database.WriteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prior, ok := s.keys[idempotencyKey]; ok {
		if string(prior) != string(value) {
			return database.WriteResult{}, errors.New("changed idempotency payload")
		}
		return database.WriteResult{Duplicate: true}, nil
	}
	s.keys[idempotencyKey] = append([]byte(nil), value...)
	s.values[key] = append([]byte(nil), value...)
	return database.WriteResult{}, nil
}

func (s *memoryStore) EnqueueModmailDelivery(_ context.Context, message nekodbv1.ModmailDeliveryMessage) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := message.GuildID + "/" + message.MessageID
	if prior, found := s.deliveries[key]; found {
		if prior.Message.MemberID != message.MemberID || prior.Message.Content != message.Content || prior.Message.Username != message.Username {
			return false, ErrUnavailable
		}
		return true, nil
	}
	now := time.Now().UTC()
	s.deliveries[key] = nekodbv1.ModmailDeliveryItem{Message: message, State: "pending", ContentDigest: contentDigest(message.Content),
		EnqueuedAt: now, ExpiresAt: now.Add(30 * 24 * time.Hour)}
	s.deliveryOrder = append(s.deliveryOrder, key)
	return false, nil
}

func (s *memoryStore) GetModmailDelivery(_ context.Context, guildID, _, messageID string) (nekodbv1.ModmailDeliveryItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, found := s.deliveries[guildID+"/"+messageID]
	return item, found, nil
}

func (s *memoryStore) ClaimModmailDelivery(_ context.Context, guildID, _, claimID string) (nekodbv1.ModmailDeliveryItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range s.deliveryOrder {
		item := s.deliveries[key]
		if item.Message.GuildID != guildID || item.State != "pending" {
			continue
		}
		item.State, item.ClaimID, item.ClaimUntil = "claimed", claimID, time.Now().UTC().Add(2*time.Minute)
		s.deliveries[key] = item
		return item, true, nil
	}
	return nekodbv1.ModmailDeliveryItem{}, false, nil
}

func (s *memoryStore) ResolveModmailDelivery(_ context.Context, guildID, _, messageID, claimID, action, channelID, channelMessageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := guildID + "/" + messageID
	item, found := s.deliveries[key]
	if !found || item.State != "claimed" || item.ClaimID != claimID {
		return ErrUnavailable
	}
	item.ClaimID, item.ClaimUntil = "", time.Time{}
	item.State = action
	if action == "delivered" {
		item.Message.Content, item.Message.Attachments = "", nil
		item.ChannelID, item.ChannelMessageID, item.DeliveredAt = channelID, channelMessageID, time.Now().UTC()
	}
	s.deliveries[key] = item
	return nil
}

func (s *memoryStore) RecoverModmailDeliveries(context.Context, string, string, string, int) (int, error) {
	return 0, s.maintenanceErr
}

func (s *memoryStore) PruneModmailDeliveries(context.Context, string, string, string, int) (int, error) {
	return 0, s.maintenanceErr
}

func (s *memoryStore) ModmailSession(_ context.Context, guild, actor, member, action, request string) (nekodbv1.ModmailSession, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := guild + "/" + member
	session, found := s.sessions[key]
	if action == "get" {
		if !found {
			return nekodbv1.ModmailSession{}, false, ErrUnavailable
		}
		return session, false, nil
	}
	receiptKey := key + "/" + request
	digest := actor + "/" + action
	if prior, exists := s.sessionRequests[receiptKey]; exists {
		if prior != digest {
			return nekodbv1.ModmailSession{}, false, ErrUnavailable
		}
		return session, true, nil
	}
	now := time.Now().UTC()
	if action == "receive" {
		if !found || session.State == "closed" {
			session = nekodbv1.ModmailSession{GuildID: guild, MemberID: member, Generation: session.Generation + 1, State: "open", CreatedAt: now}
		}
	} else if !found || session.State != "open" {
		return nekodbv1.ModmailSession{}, false, ErrUnavailable
	}
	switch action {
	case "assign":
		if session.AssignedTo != "" && session.AssignedTo != actor {
			return nekodbv1.ModmailSession{}, false, ErrUnavailable
		}
		session.AssignedTo = actor
	case "release":
		if session.AssignedTo != actor {
			return nekodbv1.ModmailSession{}, false, ErrUnavailable
		}
		session.AssignedTo = ""
	case "close":
		session.State, session.ClosedAt = "closed", now
		session.AssignedTo = ""
	case "reopen":
		session.State, session.ClosedAt, session.AssignedTo = "open", time.Time{}, ""
		session.Generation++
	case "receive":
	default:
		return nekodbv1.ModmailSession{}, false, ErrInvalidRequest
	}
	session.UpdatedAt = now
	session.RecentEvents = append(session.RecentEvents, nekodbv1.ModmailSessionEvent{Action: action, Actor: actor, At: now})
	s.sessions[key], s.sessionRequests[receiptKey] = session, digest
	return session, false, nil
}

func (s *memoryStore) AppendModmailTranscript(_ context.Context, guild, member string, generation uint64,
	messageID, actor, direction, content string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transcriptErr != nil {
		return false, s.transcriptErr
	}
	session, found := s.sessions[guild+"/"+member]
	if !found || session.State != "open" || session.Generation != generation {
		return false, ErrUnavailable
	}
	payload := strings.Join([]string{guild, member, fmt.Sprint(generation), actor, direction, content}, "\x00")
	if prior, exists := s.transcriptKeys[messageID]; exists {
		if prior != payload {
			return false, ErrUnavailable
		}
		return true, nil
	}
	now := time.Now().UTC()
	s.transcriptKeys[messageID] = payload
	s.transcripts[guild+"/"+member+"/"+fmt.Sprint(generation)+"/"+messageID] = nekodbv1.ModmailTranscriptEntry{
		GuildID: guild, MemberID: member, Generation: generation, MessageID: messageID, ActorID: actor,
		Direction: direction, Content: content, CreatedAt: now, ExpiresAt: now.Add(30 * 24 * time.Hour)}
	return false, nil
}

func (s *memoryStore) ReadModmailTranscript(_ context.Context, guild, staff, member string, generation uint64,
	cursor string, limit int) (nekodbv1.ModmailTranscriptPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transcriptErr != nil || staff == member || limit < 1 || limit > 8 || len(cursor) > 256 {
		return nekodbv1.ModmailTranscriptPage{}, ErrUnavailable
	}
	session, found := s.sessions[guild+"/"+member]
	if !found || session.Generation != generation || (session.State != "open" && session.State != "closed") {
		return nekodbv1.ModmailTranscriptPage{}, ErrUnavailable
	}
	entries := make([]nekodbv1.ModmailTranscriptEntry, 0)
	for _, entry := range s.transcripts {
		if entry.GuildID == guild && entry.MemberID == member && entry.Generation == generation && entry.ExpiresAt.After(time.Now()) {
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].MessageID < entries[j].MessageID
		}
		return entries[i].CreatedAt.Before(entries[j].CreatedAt)
	})
	start := 0
	if cursor != "" {
		for start < len(entries) && entries[start].MessageID != cursor {
			start++
		}
		if start == len(entries) {
			return nekodbv1.ModmailTranscriptPage{}, ErrUnavailable
		}
		start++
	}
	end := min(start+limit, len(entries))
	page := nekodbv1.ModmailTranscriptPage{Entries: append([]nekodbv1.ModmailTranscriptEntry(nil), entries[start:end]...), More: end < len(entries)}
	if end > start {
		page.Cursor = entries[end-1].MessageID
	}
	return page, nil
}

func (s *memoryStore) PruneModmailTranscript(_ context.Context, _, _, cursor string, limit int) (nekodbv1.ModmailTranscriptPage, int, error) {
	if cursor != "" || limit < 1 || limit > 32 {
		return nekodbv1.ModmailTranscriptPage{}, 0, ErrInvalidRequest
	}
	return nekodbv1.ModmailTranscriptPage{}, 0, nil
}

type fakeTransport struct {
	mu            sync.Mutex
	valid         bool
	member        bool
	forwardErr    error
	forwarded     []ForwardedMessage
	confirmations []string
	replies       []string
	replyErr      error
}

func (t *fakeTransport) ValidateDestination(_ context.Context, guild, channel string) error {
	if !t.valid || guild != "100" || channel != "200" {
		return ErrUnavailable
	}
	return nil
}
func (t *fakeTransport) IsGuildMember(_ context.Context, guild, user string) bool {
	return t.member && guild == "100" && user == "300"
}
func (t *fakeTransport) Forward(_ context.Context, channel string, message ForwardedMessage) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.forwardErr != nil {
		return "", t.forwardErr
	}
	if channel != "200" {
		return "", ErrUnavailable
	}
	t.forwarded = append(t.forwarded, message)
	return "400", nil
}
func (t *fakeTransport) Confirm(_ context.Context, user, message string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if user != "300" {
		return ErrInvalidRequest
	}
	t.confirmations = append(t.confirmations, message)
	return nil
}
func (t *fakeTransport) Reply(_ context.Context, user, content string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if user != "300" || t.replyErr != nil {
		return "", ErrUnavailable
	}
	t.replies = append(t.replies, content)
	return "700", nil
}

func deliverIncomingForReply(t *testing.T, service *Service) {
	t.Helper()
	if err := service.HandleDM(context.Background(), IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "Please contact me."}); err != nil {
		t.Fatalf("seed delivered Modmail message: %v", err)
	}
}

func TestModmailForwardsOnceAndStoresOnlyDeliveryMetadata(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	if err := service.SetChannel(ctx, "101", "201", "501"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("channel from a different guild replaced the fixed destination: %v", err)
	}
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "Please help me with a private issue.",
		Timestamp:   time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
		Attachments: []Attachment{{Name: "evidence.png", URL: "https://cdn.discordapp.com/attachments/1/2/evidence.png"}}}
	if err := service.HandleDM(ctx, message); err != nil {
		t.Fatal(err)
	}
	if len(transport.forwarded) != 1 || len(transport.confirmations) != 1 || transport.confirmations[0] != confirmationDelivered {
		t.Fatalf("forward count=%d confirmations=%v", len(transport.forwarded), transport.confirmations)
	}
	forwarded := transport.forwarded[0]
	if forwarded.MessageID != message.ID || forwarded.UserID != message.UserID || forwarded.Content != message.Content ||
		forwarded.Timestamp != message.Timestamp || len(forwarded.Attachments) != 1 {
		t.Fatalf("forwarded message=%+v", forwarded)
	}
	if err := service.HandleDM(ctx, message); err != nil {
		t.Fatal(err)
	}
	if len(transport.forwarded) != 1 || transport.confirmations[len(transport.confirmations)-1] != confirmationDuplicate {
		t.Fatalf("duplicate delivery repeated: forwards=%d confirmations=%v", len(transport.forwarded), transport.confirmations)
	}
	stored, found, err := store.Get(ctx, deliveryKey(message.ID))
	if err != nil || !found {
		t.Fatalf("delivery metadata found=%v err=%v", found, err)
	}
	var record deliveryRecord
	if err := json.Unmarshal(stored, &record); err != nil || record.ChannelMessageID != "400" || record.GuildID != "100" || record.ChannelID != "200" {
		t.Fatalf("delivery record=%+v err=%v", record, err)
	}
	if strings.Contains(string(stored), message.Content) {
		t.Fatal("private DM content was persisted in the delivery metadata")
	}
	configured, available, err := service.CommandStatus(ctx, "100")
	if err != nil || !configured || !available {
		t.Fatalf("configured guild status=%v/%v err=%v", configured, available, err)
	}
	configured, available, err = service.CommandStatus(ctx, "101")
	if err != nil || configured || available {
		t.Fatalf("other guild saw Modmail configuration: %v/%v err=%v", configured, available, err)
	}
}

func TestDurableModmailQueueResumesAfterServiceRestart(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	ctx := context.Background()
	first, err := New(store, transport)
	if err != nil || first.EnableDurableOutbox(true) != nil {
		t.Fatalf("enable durable queue: service=%v err=%v", first, err)
	}
	if err := first.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "601", UserID: "300", Username: "Neko", Content: "Please help @everyone.",
		Timestamp: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	if err := first.HandleDM(ctx, message); err != nil {
		t.Fatalf("durable enqueue: %v", err)
	}
	if len(transport.forwarded) != 0 || len(transport.confirmations) != 1 || transport.confirmations[0] != confirmationQueued {
		t.Fatalf("enqueue must report pending without forwarding: forwarded=%d confirmations=%v", len(transport.forwarded), transport.confirmations)
	}

	// A new Service instance models a process restart; it has only the shared
	// persistent store and the recovered NekoDB outbox entry.
	restarted, err := New(store, transport)
	if err != nil || restarted.EnableDurableOutbox(true) != nil {
		t.Fatalf("restart durable queue: service=%v err=%v", restarted, err)
	}
	processed, err := restarted.ProcessPendingDeliveries(ctx, "900", 8)
	if err != nil || processed != 1 || len(transport.forwarded) != 1 {
		t.Fatalf("restart processing processed=%d forwarded=%d err=%v", processed, len(transport.forwarded), err)
	}
	if !strings.Contains(transport.forwarded[0].Content, "@\u200beveryone") {
		t.Fatalf("queued forwarding did not neutralize mentions: %q", transport.forwarded[0].Content)
	}
	item, found, err := restarted.durableDeliveries.GetModmailDelivery(ctx, "100", "900", "601")
	if err != nil || !found || item.State != "delivered" || item.Message.Content != "" || item.ChannelMessageID != "400" {
		t.Fatalf("durable delivery receipt=%+v found=%v err=%v", item, found, err)
	}
	if err := restarted.HandleDM(ctx, message); err != nil {
		t.Fatalf("duplicate Modmail event: %v", err)
	}
	if len(transport.forwarded) != 1 || transport.confirmations[len(transport.confirmations)-1] != confirmationDuplicate {
		t.Fatalf("duplicate event reposted: forwarded=%d confirmations=%v", len(transport.forwarded), transport.confirmations)
	}
}

func TestDurableModmailAmbiguousSendIsNotRetried(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true, forwardErr: errors.New("ambiguous transport result")}
	service, err := New(store, transport)
	if err != nil || service.EnableDurableOutbox(true) != nil {
		t.Fatalf("enable durable queue: service=%v err=%v", service, err)
	}
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "602", UserID: "300", Username: "Neko", Content: "Private request", Timestamp: time.Now().UTC()}
	if err := service.HandleDM(ctx, message); err != nil {
		t.Fatal(err)
	}
	if processed, err := service.ProcessPendingDeliveries(ctx, "900", 8); !errors.Is(err, ErrUnavailable) || processed != 1 {
		t.Fatalf("ambiguous processing processed=%d err=%v", processed, err)
	}
	item, found, err := service.durableDeliveries.GetModmailDelivery(ctx, "100", "900", message.ID)
	if err != nil || !found || item.State != "unknown" || item.Message.Content != message.Content {
		t.Fatalf("ambiguous delivery state=%+v found=%v err=%v", item, found, err)
	}
	if processed, err := service.ProcessPendingDeliveries(ctx, "900", 8); err != nil || processed != 0 || len(transport.forwarded) != 0 {
		t.Fatalf("unknown delivery was retried: processed=%d forwarded=%d err=%v", processed, len(transport.forwarded), err)
	}
}

func TestDurableModmailMaintenancePreservesStageAndRemoteCode(t *testing.T) {
	ctx := context.Background()
	remoteErr := &database.RemoteError{Code: "INVALID_REQUEST"}
	store := newMemoryStore()
	store.maintenanceErr = remoteErr
	service, err := New(store, &fakeTransport{valid: true, member: true})
	if err != nil || service.EnableDurableOutbox(true) != nil {
		t.Fatalf("enable durable outbox: service=%v err=%v", service, err)
	}
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	_, err = service.PruneExpiredDeliveries(ctx, "900", 8)
	var maintenanceErr *MaintenanceError
	if !errors.As(err, &maintenanceErr) || maintenanceErr.Stage != "prune_deliveries" || maintenanceErr.Code != "INVALID_REQUEST" ||
		!errors.Is(err, ErrUnavailable) {
		t.Fatalf("prune failure lost stage/code: error=%T %+v", err, maintenanceErr)
	}
	_, err = service.ProcessPendingDeliveries(ctx, "900", 8)
	if !errors.As(err, &maintenanceErr) || maintenanceErr.Stage != "recover_deliveries" || maintenanceErr.Code != "INVALID_REQUEST" {
		t.Fatalf("recovery failure lost stage/code: error=%T %+v", err, maintenanceErr)
	}
}

func TestModmailMaintenanceIsNoopWithoutGuildConfiguration(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	service, err := New(store, &fakeTransport{valid: true, member: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnableDurableOutbox(true); err != nil {
		t.Fatal(err)
	}
	if err := service.EnableTranscripts(true); err != nil {
		t.Fatal(err)
	}
	if count, err := service.PruneExpiredDeliveries(ctx, "900", 8); err != nil || count != 0 {
		t.Fatalf("unconfigured delivery pruning count=%d err=%v, want no-op", count, err)
	}
	if count, err := service.PruneExpiredTranscripts(ctx, "900", 8); err != nil || count != 0 {
		t.Fatalf("unconfigured transcript pruning count=%d err=%v, want no-op", count, err)
	}
}

func TestOptInModmailTranscriptsPersistDeliveredMessagesAndRepairRetries(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnableTranscripts(true); err != nil {
		t.Fatalf("enable transcript archive: %v", err)
	}
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "A private message."}
	store.transcriptErr = ErrUnavailable
	if err := service.HandleDM(ctx, message); !errors.Is(err, ErrTranscriptUnavailable) {
		t.Fatalf("archive failure returned %v", err)
	}
	if len(transport.forwarded) != 1 || transport.confirmations[len(transport.confirmations)-1] != confirmationArchive {
		t.Fatalf("delivered message was mishandled on archive failure: forwards=%d confirmations=%v", len(transport.forwarded), transport.confirmations)
	}
	store.transcriptErr = nil
	if err := service.HandleDM(ctx, message); err != nil {
		t.Fatalf("delivery retry could not repair transcript: %v", err)
	}
	if len(transport.forwarded) != 1 {
		t.Fatalf("transcript repair reposted the already delivered DM: forwards=%d", len(transport.forwarded))
	}
	if len(store.transcripts) != 1 {
		t.Fatalf("transcript entries=%d, want one", len(store.transcripts))
	}
	for _, entry := range store.transcripts {
		if entry.GuildID != "100" || entry.MemberID != "300" || entry.Generation != 1 || entry.MessageID != "600" ||
			entry.Direction != "member" || entry.Content != message.Content {
			t.Fatalf("stored Modmail entry=%+v", entry)
		}
	}
	if err := service.Reply(ctx, "100", "900", "300", "A private reply.", "701"); err != nil {
		t.Fatalf("staff reply failed: %v", err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "A private reply.", "701"); err != nil {
		t.Fatalf("staff reply retry failed: %v", err)
	}
	if len(transport.replies) != 1 || len(store.transcripts) != 2 {
		t.Fatalf("reply retry duplicated delivery or transcript: replies=%d transcripts=%d", len(transport.replies), len(store.transcripts))
	}
	page, generation, err := service.ReadTranscript(ctx, "100", "900", "300", "", 8)
	if err != nil || generation != 1 || len(page.Entries) != 2 || page.Entries[0].Content != message.Content ||
		page.Entries[1].Direction != "staff" || page.Entries[1].Content != "A private reply." {
		t.Fatalf("private transcript read page=%+v generation=%d err=%v", page, generation, err)
	}
}

func TestModmailPersistsSessionAndEnforcesAssignmentAndClose(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	service.cooldown = 0
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	if err := service.HandleDM(ctx, IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "Please help."}); err != nil {
		t.Fatal(err)
	}
	session, err := service.Session(ctx, "100", "900", "300")
	if err != nil || session.State != "open" || session.Generation != 1 || len(session.RecentEvents) != 1 {
		t.Fatalf("received DM did not create a durable session: %+v err=%v", session, err)
	}
	session, err = service.TransitionSession(ctx, "100", "900", "300", "assign", "700")
	if err != nil || session.AssignedTo != "900" {
		t.Fatalf("assignment session=%+v err=%v", session, err)
	}
	if err := service.Reply(ctx, "100", "901", "300", "A reply", "701"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("different moderator replied to assigned session: %v", err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "A reply", "702"); err != nil {
		t.Fatalf("assigned moderator could not reply: %v", err)
	}
	closed, err := service.TransitionSession(ctx, "100", "900", "300", "close", "703")
	if err != nil || closed.State != "closed" || closed.AssignedTo != "" {
		t.Fatalf("closed session retained its moderator assignment: %+v err=%v", closed, err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "A late reply", "704"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed session accepted a staff reply: %v", err)
	}
	if err := service.HandleDM(ctx, IncomingMessage{ID: "601", UserID: "300", Username: "Neko", Content: "I have another question."}); err != nil {
		t.Fatalf("new member DM did not reopen the session: %v", err)
	}
	session, err = service.Session(ctx, "100", "900", "300")
	if err != nil || session.State != "open" || session.Generation != 2 || session.AssignedTo != "" {
		t.Fatalf("new DM session=%+v err=%v", session, err)
	}
}

func TestStaffReplyIsGuildBoundIdempotentAndStoresNoMessageBody(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "unsolicited", "500"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("reply to a member without a delivered Modmail request was allowed: %v", err)
	}
	deliverIncomingForReply(t, service)
	content := "Please send the details to @team privately."
	if err := service.Reply(ctx, "100", "900", "300", content, "501"); err != nil {
		t.Fatal(err)
	}
	if len(transport.replies) != 1 || strings.Contains(transport.replies[0], "@team") || !strings.Contains(transport.replies[0], "@\u200bteam") {
		t.Fatalf("reply was not safely delivered: %q", transport.replies)
	}
	if err := service.Reply(ctx, "100", "900", "300", content, "501"); err != nil || len(transport.replies) != 1 {
		t.Fatalf("identical replay sent a duplicate: count=%d err=%v", len(transport.replies), err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "changed payload", "501"); !errors.Is(err, ErrUnavailable) || len(transport.replies) != 1 {
		t.Fatalf("changed replay was accepted or delivered: count=%d err=%v", len(transport.replies), err)
	}
	if err := service.Reply(ctx, "101", "900", "300", content, "502"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("reply escaped configured guild: %v", err)
	}
	stored, found, err := store.Get(ctx, replyKey("501"))
	var record replyRecord
	if err != nil || !found || json.Unmarshal(stored, &record) != nil || record.State != "delivered" || record.DiscordID != "700" ||
		strings.Contains(string(stored), "Please send the details") {
		t.Fatalf("stored reply metadata=%s found=%v err=%v", stored, found, err)
	}
}

func TestAmbiguousStaffReplyIsNotAutomaticallyRetried(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true, replyErr: errors.New("synthetic uncertain Discord result")}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := service.SetChannel(ctx, "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	deliverIncomingForReply(t, service)
	if err := service.Reply(ctx, "100", "900", "300", "Hello", "501"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ambiguous reply err=%v", err)
	}
	if err := service.Reply(ctx, "100", "900", "300", "Hello", "501"); !errors.Is(err, ErrUnavailable) || len(transport.replies) != 0 {
		t.Fatalf("ambiguous reply was retried: deliveries=%d err=%v", len(transport.replies), err)
	}
	stored, found, err := store.Get(ctx, replyKey("501"))
	var record replyRecord
	if err != nil || !found || json.Unmarshal(stored, &record) != nil || record.State != "pending" {
		t.Fatalf("ambiguity marker=%s found=%v err=%v", stored, found, err)
	}
}

func TestSeparateModmailServicesCannotSendSameStaffReplyTwice(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	first, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetChannel(context.Background(), "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	deliverIncomingForReply(t, first)
	barrier := &concurrentReadBarrier{Store: store, release: make(chan struct{})}
	first.store = barrier
	second, err := New(barrier, transport)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(2)
	results := make(chan error, 2)
	for _, service := range []*Service{first, second} {
		go func(current *Service) {
			defer wait.Done()
			<-start
			results <- current.Reply(context.Background(), "100", "900", "300", "A single private reply.", "501")
		}(service)
	}
	close(start)
	wait.Wait()
	close(results)
	delivered := 0
	for err := range results {
		if err == nil {
			delivered++
		}
	}
	if len(transport.replies) != 1 || delivered != 1 {
		t.Fatalf("separate services sent %d replies and reported %d delivered outcomes", len(transport.replies), delivered)
	}
}

func TestModmailDoesNotForwardUnconfiguredNonMemberOrUnsafeAttachments(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "hello"}
	if err := service.HandleDM(context.Background(), message); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unconfigured message err=%v", err)
	}
	if len(transport.forwarded) != 0 || transport.confirmations[len(transport.confirmations)-1] != confirmationUnavailable {
		t.Fatalf("unconfigured message was forwarded or not reported: %+v", transport)
	}
	if err := service.SetChannel(context.Background(), "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	transport.member = false
	message.ID = "601"
	if err := service.HandleDM(context.Background(), message); !errors.Is(err, ErrUnavailable) || len(transport.forwarded) != 0 {
		t.Fatalf("non-member message err=%v forwards=%d", err, len(transport.forwarded))
	}
	transport.member = true
	message.ID = "602"
	message.Attachments = []Attachment{{Name: "unsafe", URL: "https://example.com/steal"}}
	if err := service.HandleDM(context.Background(), message); !errors.Is(err, ErrInvalidRequest) || len(transport.forwarded) != 0 {
		t.Fatalf("unsafe attachment err=%v forwards=%d", err, len(transport.forwarded))
	}
}

func TestModmailFailedForwardDoesNotClaimDelivery(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true, forwardErr: errors.New("synthetic transport failure")}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetChannel(context.Background(), "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "hello"}
	if err := service.HandleDM(context.Background(), message); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed forward err=%v", err)
	}
	if len(transport.confirmations) == 0 || transport.confirmations[len(transport.confirmations)-1] != confirmationUncertain {
		t.Fatalf("failed forward was acknowledged as delivered: %v", transport.confirmations)
	}
	stored, found, _ := store.Get(context.Background(), deliveryKey(message.ID))
	var record deliveryRecord
	if !found || json.Unmarshal(stored, &record) != nil || record.State != "pending" {
		t.Fatalf("failed forward did not preserve an ambiguity marker: found=%v record=%+v", found, record)
	}
	if err := service.HandleDM(context.Background(), message); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("retry of ambiguous delivery should remain held: %v", err)
	}
	if len(transport.forwarded) != 0 {
		t.Fatalf("ambiguous retry forwarded a duplicate: %d", len(transport.forwarded))
	}
}

func TestConcurrentDuplicateModmailMessageForwardsOnce(t *testing.T) {
	store, transport := newMemoryStore(), &fakeTransport{valid: true, member: true}
	service, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetChannel(context.Background(), "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "hello"}
	const attempts = 16
	var wait sync.WaitGroup
	wait.Add(attempts)
	for range attempts {
		go func() {
			defer wait.Done()
			_ = service.HandleDM(context.Background(), message)
		}()
	}
	wait.Wait()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.forwarded) != 1 {
		t.Fatalf("concurrent duplicate source message forwarded %d times", len(transport.forwarded))
	}
}

func TestSeparateModmailProcessesCannotClaimSameSourceMessage(t *testing.T) {
	store := newMemoryStore()
	transport := &fakeTransport{valid: true, member: true}
	first, err := New(store, transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetChannel(context.Background(), "100", "200", "500"); err != nil {
		t.Fatal(err)
	}
	barrier := &concurrentReadBarrier{Store: store, release: make(chan struct{})}
	second, err := New(barrier, transport)
	if err != nil {
		t.Fatal(err)
	}
	first.store = barrier
	message := IncomingMessage{ID: "600", UserID: "300", Username: "Neko", Content: "hello"}
	var wait sync.WaitGroup
	wait.Add(2)
	for _, service := range []*Service{first, second} {
		go func(service *Service) {
			defer wait.Done()
			_ = service.HandleDM(context.Background(), message)
		}(service)
	}
	wait.Wait()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.forwarded) != 1 {
		t.Fatalf("independent service instances forwarded source message %d times", len(transport.forwarded))
	}
}

func TestModmailQueueOverflowNoticeDoesNotClaimDelivery(t *testing.T) {
	service, err := New(newMemoryStore(), &fakeTransport{valid: true, member: true})
	if err != nil {
		t.Fatal(err)
	}
	transport := service.transport.(*fakeTransport)
	if err := service.NotifyQueueFull(context.Background(), "300"); err != nil {
		t.Fatal(err)
	}
	if len(transport.confirmations) != 1 || transport.confirmations[0] != confirmationUnavailable {
		t.Fatalf("overload response=%v", transport.confirmations)
	}
	if err := service.NotifyQueueFull(context.Background(), "not-an-id"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid user id err=%v", err)
	}
}
