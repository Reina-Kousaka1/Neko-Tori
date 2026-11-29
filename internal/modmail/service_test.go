package modmail

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
)

type memoryStore struct {
	mu     sync.Mutex
	values map[string][]byte
	keys   map[string][]byte
}

type concurrentReadBarrier struct {
	Store
	mu       sync.Mutex
	arrivals int
	release  chan struct{}
}

func (s *concurrentReadBarrier) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if strings.HasPrefix(key, deliveryKeyPrefix) {
		s.mu.Lock()
		s.arrivals++
		if s.arrivals == 2 {
			close(s.release)
		}
		s.mu.Unlock()
		<-s.release
	}
	return s.Store.Get(ctx, key)
}

func newMemoryStore() *memoryStore {
	return &memoryStore{values: map[string][]byte{}, keys: map[string][]byte{}}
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

type fakeTransport struct {
	mu            sync.Mutex
	valid         bool
	member        bool
	forwardErr    error
	forwarded     []ForwardedMessage
	confirmations []string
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
