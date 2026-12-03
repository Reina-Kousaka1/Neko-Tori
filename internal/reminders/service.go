package reminders

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

var ErrUnavailable = errors.New("reminder delivery is unavailable")

// ProcessingError identifies the durable worker stage without exposing reminder
// contents or transport details to logs.
type ProcessingError struct {
	Stage string
	Err   error
}

func (e *ProcessingError) Error() string { return "reminder processing failed" }
func (e *ProcessingError) Unwrap() error { return e.Err }

type Store interface {
	ClaimDueReminder(context.Context, string) (v1.ReminderItem, bool, error)
	ResolveReminder(context.Context, string, string, string, string, string) error
	MaintainReminders(context.Context, string, string, int) (int, error)
}

type Sender interface {
	SendReminder(context.Context, string, string) error
}

type Service struct {
	store  Store
	sender Sender
	now    func() time.Time
}

func New(store Store, sender Sender) (*Service, error) {
	if store == nil || sender == nil {
		return nil, ErrUnavailable
	}
	return &Service{store: store, sender: sender, now: time.Now}, nil
}

// ProcessOne claims at most one due item. A failed or ambiguous Discord send
// is made terminal in NekoDB; it is never blindly retried and duplicated.
func (s *Service) ProcessOne(ctx context.Context) (bool, error) {
	if s == nil || s.store == nil || s.sender == nil || ctx == nil {
		return false, ErrUnavailable
	}
	claimID, err := randomID()
	if err != nil {
		return false, &ProcessingError{Stage: "claim_id", Err: errors.Join(ErrUnavailable, err)}
	}
	item, found, err := s.store.ClaimDueReminder(ctx, claimID)
	if err != nil {
		return false, &ProcessingError{Stage: "claim", Err: err}
	}
	if !found {
		return false, nil
	}
	if item.State != "claimed" || item.ID == "" || item.GuildID == "" || item.UserID == "" || item.Text == "" || item.ClaimID != claimID {
		resolveErr := s.store.ResolveReminder(ctx, item.GuildID, item.UserID, item.ID, claimID, "unknown")
		return true, &ProcessingError{Stage: "validate_claim", Err: errors.Join(ErrUnavailable, resolveErr)}
	}
	sendErr := s.sender.SendReminder(ctx, item.UserID, item.Text)
	resolution := "delivered"
	if sendErr != nil {
		resolution = "unknown"
	}
	resolveErr := s.store.ResolveReminder(ctx, item.GuildID, item.UserID, item.ID, claimID, resolution)
	if sendErr != nil || resolveErr != nil {
		stage := "resolve"
		if sendErr != nil && resolveErr != nil {
			stage = "deliver_and_resolve"
		} else if sendErr != nil {
			stage = "deliver"
		}
		return true, &ProcessingError{Stage: stage, Err: errors.Join(ErrUnavailable, sendErr, resolveErr)}
	}
	return true, nil
}

// Maintain performs one bounded expired-claim recovery page and one retention
// cleanup page. Callers schedule this independently from Discord callbacks.
func (s *Service) Maintain(ctx context.Context) error {
	if s == nil || s.store == nil || ctx == nil {
		return ErrUnavailable
	}
	requestID, err := randomID()
	if err != nil {
		return &ProcessingError{Stage: "recover_request_id", Err: errors.Join(ErrUnavailable, err)}
	}
	if _, err := s.store.MaintainReminders(ctx, "recover", requestID, 32); err != nil {
		return &ProcessingError{Stage: "recover", Err: err}
	}
	requestID, err = randomID()
	if err != nil {
		return &ProcessingError{Stage: "prune_request_id", Err: errors.Join(ErrUnavailable, err)}
	}
	if _, err = s.store.MaintainReminders(ctx, "prune", requestID, 32); err != nil {
		return &ProcessingError{Stage: "prune", Err: err}
	}
	return nil
}

func randomID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}
