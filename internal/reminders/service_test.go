package reminders

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type storeStub struct {
	item   v1.ReminderItem
	found  bool
	claim  string
	result []string
}

func (s *storeStub) ClaimDueReminder(_ context.Context, claimID string) (v1.ReminderItem, bool, error) {
	s.claim = claimID
	s.item.ClaimID = claimID
	return s.item, s.found, nil
}
func (s *storeStub) ResolveReminder(_ context.Context, _, _, _, _, action string) error {
	s.result = append(s.result, action)
	return nil
}
func (*storeStub) MaintainReminders(context.Context, string, string, int) (int, error) { return 0, nil }

type senderStub struct{ err error }

func (s senderStub) SendReminder(context.Context, string, string) error { return s.err }

func TestProcessOnePersistsDeliveryAndNeverRetriesAmbiguousSend(t *testing.T) {
	for _, test := range []struct {
		name       string
		sendErr    error
		resolution string
	}{
		{name: "sent", resolution: "delivered"},
		{name: "ambiguous failure", sendErr: errors.New("transport failed"), resolution: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &storeStub{found: true, item: v1.ReminderItem{GuildID: "guild", UserID: "user", ID: "reminder",
				Text: "take a break", State: "claimed", DueAt: time.Now().Add(-time.Minute)}}
			service, err := New(store, senderStub{err: test.sendErr})
			if err != nil {
				t.Fatal(err)
			}
			processed, processErr := service.ProcessOne(context.Background())
			if !processed || (test.sendErr == nil && processErr != nil) || (test.sendErr != nil && processErr == nil) {
				t.Fatalf("processed=%v err=%v", processed, processErr)
			}
			if len(store.result) != 1 || store.result[0] != test.resolution || store.claim == "" {
				t.Fatalf("claim=%q resolutions=%v", store.claim, store.result)
			}
		})
	}
}

func TestProcessOneDoesNothingWhenQueueIsEmpty(t *testing.T) {
	store := &storeStub{}
	service, err := New(store, senderStub{})
	if err != nil {
		t.Fatal(err)
	}
	processed, err := service.ProcessOne(context.Background())
	if err != nil || processed {
		t.Fatalf("processed=%v err=%v", processed, err)
	}
}
