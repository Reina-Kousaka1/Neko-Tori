// Package database is Neko-Tori's least-privilege NekoDB protocol adapter.
package database

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/catalog"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	nekodbclient "github.com/Reina-Kousaka1/NekoDB/client"
	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

var (
	ErrRemoteRejected       = errors.New("NekoDB rejected the operation")
	ErrInvalidResponse      = errors.New("NekoDB returned an incomplete response")
	ErrTLSReloadUnavailable = errors.New("NekoDB TLS reload is unavailable")
	// ErrRewardCooldown indicates that a reward's configured cooldown is active.
	ErrRewardCooldown error = rewardCooldownError{}
	// ErrDailyCooldown is retained as an alias for existing daily-reward callers.
	ErrDailyCooldown                 = ErrRewardCooldown
	ErrInsufficientFunds       error = insufficientFundsError{}
	ErrExperienceNotConfigured error = experienceNotConfiguredError{}
	ErrPurchaseNotFound        error = purchaseNotFoundError{}
	ErrAlreadyRefunded         error = alreadyRefundedError{}
	ErrItemSoldOut             error = itemSoldOutError{}
	ErrItemNotOwned            error = wardrobeItemNotOwnedError{}
	ErrItemEquipped            error = wardrobeItemEquippedError{}
	ErrWardrobePresetNotFound  error = wardrobePresetNotFoundError{}
	ErrSocialConsentRequired   error = socialConsentRequiredError{}
	ErrSocialCooldown          error = socialCooldownError{}
	ErrCareerNotSelected       error = careerNotSelectedError{}
	ErrCareerActionLocked      error = careerActionLockedError{}
	ErrAchievementLocked       error = achievementLockedError{}
	ErrAchievementClaimed      error = achievementClaimedError{}
)

var profileScopePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var marketplaceListingIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var marketplaceCursorPattern = regexp.MustCompile(`^[0-9]{1,13}:[a-f0-9]{64}$`)
var stockAssetIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type socialConsentRequiredError struct{}

func (socialConsentRequiredError) Error() string {
	return "both members must opt in to social interactions"
}
func (socialConsentRequiredError) IsSocialConsentRequired() bool { return true }

type socialCooldownError struct{}

func (socialCooldownError) Error() string          { return "social interaction is on cooldown" }
func (socialCooldownError) IsSocialCooldown() bool { return true }

type careerNotSelectedError struct{}

func (careerNotSelectedError) Error() string             { return "a career must be selected before practice" }
func (careerNotSelectedError) IsCareerNotSelected() bool { return true }

type careerActionLockedError struct{}

func (careerActionLockedError) Error() string {
	return "career action is locked until its required level"
}
func (careerActionLockedError) IsCareerActionLocked() bool { return true }

type achievementLockedError struct{}

func (achievementLockedError) Error() string             { return "achievement requirements are not met" }
func (achievementLockedError) IsAchievementLocked() bool { return true }

type achievementClaimedError struct{}

func (achievementClaimedError) Error() string              { return "achievement reward was already claimed" }
func (achievementClaimedError) IsAchievementClaimed() bool { return true }

type itemSoldOutError struct{}

func (itemSoldOutError) Error() string       { return "catalog item is sold out" }
func (itemSoldOutError) IsItemSoldOut() bool { return true }

type wardrobeItemNotOwnedError struct{}

func (wardrobeItemNotOwnedError) Error() string        { return "cosmetic item is not owned in this server" }
func (wardrobeItemNotOwnedError) IsItemNotOwned() bool { return true }

type wardrobeItemEquippedError struct{}

func (wardrobeItemEquippedError) Error() string        { return "the last owned copy is equipped" }
func (wardrobeItemEquippedError) IsItemEquipped() bool { return true }

type wardrobePresetNotFoundError struct{}

func (wardrobePresetNotFoundError) Error() string          { return "wardrobe preset was not found" }
func (wardrobePresetNotFoundError) IsPresetNotFound() bool { return true }

type purchaseNotFoundError struct{}

func (purchaseNotFoundError) Error() string {
	return "purchase reference is unavailable for this account"
}
func (purchaseNotFoundError) IsPurchaseNotFound() bool { return true }

type alreadyRefundedError struct{}

func (alreadyRefundedError) Error() string           { return "purchase was already refunded" }
func (alreadyRefundedError) IsAlreadyRefunded() bool { return true }

type rewardCooldownError struct{}

func (rewardCooldownError) Error() string    { return "economy reward is on cooldown" }
func (rewardCooldownError) IsCooldown() bool { return true }

type insufficientFundsError struct{}

func (insufficientFundsError) Error() string             { return "wallet balance is insufficient" }
func (insufficientFundsError) IsInsufficientFunds() bool { return true }

type experienceNotConfiguredError struct{}

func (experienceNotConfiguredError) Error() string {
	return "NekoDB experience command is not configured"
}
func (experienceNotConfiguredError) IsUnconfigured() bool { return true }

type requester interface {
	Do(context.Context, v1.Request) (v1.Response, error)
}

// Database binds the Neko-Tori process to exactly one explicit namespace.
// The NekoDB principal must independently grant only the needed operations.
type Database struct {
	client         requester
	namespace      string
	caFile         string
	clientCertFile string
	clientKeyFile  string
}

type RemoteError struct{ Code string }

func (e *RemoteError) Error() string { return fmt.Sprintf("%v: %s", ErrRemoteRejected, e.Code) }
func (e *RemoteError) Unwrap() error { return ErrRemoteRejected }
func (e *RemoteError) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// IsTransactionConflict reports whether NekoDB explicitly confirmed that a
// transaction was not committed because its observed state changed.
func (e *RemoteError) IsTransactionConflict() bool {
	return e != nil && e.Code == "TRANSACTION_CONFLICT"
}

type WriteResult struct {
	Duplicate bool
	Sequence  uint64
	Digest    string
}

type DailyClaim struct {
	Reward    int64
	Balance   int64
	Streak    uint64
	ClaimedAt time.Time
	Duplicate bool
}

// ServerCapabilities describes the authenticated, role-filtered NekoDB
// protocol operations available to this client identity.
type ServerCapabilities struct {
	ProtocolVersion int      `json:"protocol_version"`
	Operations      []string `json:"operations"`
}

const maxCapabilitiesPayloadBytes = 8 * 1024

var requiredNekoDBOperations = []string{
	"capabilities", "command-execute", "counter-read", "counter-write", "delete", "economy-history",
	"economy-reconcile", "get", "hash-read", "hash-write", "health", "list-read", "list-write",
	"moderation-automod", "moderation-history", "put", "readiness", "set-read", "set-write",
	"sorted-set-read", "sorted-set-write",
}

// RequiredOperations returns the operation grants used by Neko-Tori's current
// adapter. The returned slice is independent of package state.
func RequiredOperations() []string {
	return append([]string(nil), requiredNekoDBOperations...)
}

// ServerCapabilities fetches the effective operation grants over the
// authenticated protocol connection. It returns only the server's bounded,
// role-filtered operation names; namespace identifiers are never requested.
func (db *Database) ServerCapabilities(ctx context.Context) (ServerCapabilities, error) {
	response, err := db.do(ctx, v1.Request{Operation: "capabilities"})
	if err != nil {
		return ServerCapabilities{}, err
	}
	if len(response.Value) == 0 || len(response.Value) > maxCapabilitiesPayloadBytes {
		return ServerCapabilities{}, ErrInvalidResponse
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Value))
	decoder.DisallowUnknownFields()
	var capabilities ServerCapabilities
	if decoder.Decode(&capabilities) != nil || decoder.Decode(new(any)) != io.EOF ||
		capabilities.ProtocolVersion != v1.Version || len(capabilities.Operations) == 0 || len(capabilities.Operations) > 64 {
		return ServerCapabilities{}, ErrInvalidResponse
	}
	previous := ""
	for _, operation := range capabilities.Operations {
		if !validCapabilityOperation(operation) || operation <= previous {
			return ServerCapabilities{}, ErrInvalidResponse
		}
		previous = operation
	}
	return capabilities, nil
}

// VerifyRequiredOperations reports the configured adapter grants absent from
// the effective principal. It does not infer grants from command definitions.
func (db *Database) VerifyRequiredOperations(ctx context.Context) ([]string, error) {
	capabilities, err := db.ServerCapabilities(ctx)
	if err != nil {
		return nil, err
	}
	granted := make(map[string]struct{}, len(capabilities.Operations))
	for _, operation := range capabilities.Operations {
		granted[operation] = struct{}{}
	}
	missing := make([]string, 0)
	for _, operation := range requiredNekoDBOperations {
		if _, ok := granted[operation]; !ok {
			missing = append(missing, operation)
		}
	}
	return missing, nil
}

func validCapabilityOperation(operation string) bool {
	if operation == "" || len(operation) > 64 {
		return false
	}
	for index, char := range operation {
		if !(char >= 'a' && char <= 'z' || index > 0 && char >= '0' && char <= '9' || index > 0 && char == '-') {
			return false
		}
	}
	return true
}

// SortedScore is one persisted guild-scoped score returned in rank order.
type SortedScore struct {
	Member string
	Score  int64
}

// New constructs the official NekoDB client with TLS 1.3, the configured
// server identity, a dedicated CA, and this runtime's individual client cert.
func New(cfg config.Config) (*Database, error) {
	if cfg.DatabaseNamespace == "" || cfg.DatabaseTimeout <= 0 {
		return nil, errors.New("Neko-Tori NekoDB configuration is incomplete")
	}
	client, err := nekodbclient.New(nekodbclient.Config{
		Address: cfg.DatabaseAddress, ServerName: cfg.DatabaseName,
		CAFile: cfg.DatabaseCA, ClientCert: cfg.ClientCert, ClientKey: cfg.ClientKey,
		Timeout: cfg.DatabaseTimeout,
	})
	if err != nil {
		return nil, errors.New("unable to initialize authenticated NekoDB client")
	}
	return &Database{client: client, namespace: cfg.DatabaseNamespace, caFile: cfg.DatabaseCA,
		clientCertFile: cfg.ClientCert, clientKeyFile: cfg.ClientKey}, nil
}

// ReloadTLS validates and installs the certificate material at the configured
// paths. The NekoDB client keeps its previous identity if validation fails.
func (db *Database) ReloadTLS() error {
	if db == nil || db.client == nil || db.caFile == "" || db.clientCertFile == "" || db.clientKeyFile == "" {
		return ErrTLSReloadUnavailable
	}
	reloader, ok := db.client.(interface {
		ReloadTLS(caFile, clientCertFile, clientKeyFile string) error
	})
	if !ok {
		return ErrTLSReloadUnavailable
	}
	return reloader.ReloadTLS(db.caFile, db.clientCertFile, db.clientKeyFile)
}

// NewWithRequester is intended for focused adapter tests and controlled
// composition; production callers should use New.
func newWithRequester(namespace string, client requester) (*Database, error) {
	if namespace == "" || client == nil {
		return nil, errors.New("Neko-Tori NekoDB configuration is incomplete")
	}
	return &Database{client: client, namespace: namespace}, nil
}

// Close releases idle authenticated transport connections during process shutdown.
func (db *Database) Close() error {
	if db == nil || db.client == nil {
		return nil
	}
	closer, ok := db.client.(interface{ Close() error })
	if !ok {
		return nil
	}
	return closer.Close()
}

func (db *Database) Health(ctx context.Context) error {
	_, err := db.do(ctx, v1.Request{Operation: "health"})
	return err
}

func (db *Database) Readiness(ctx context.Context) (*v1.StorageStats, error) {
	response, err := db.do(ctx, v1.Request{Operation: "readiness"})
	if err != nil {
		return nil, err
	}
	if response.Stats == nil || !validReadinessStats(*response.Stats) {
		return nil, ErrInvalidResponse
	}
	return response.Stats, nil
}

func validReadinessStats(stats v1.StorageStats) bool {
	return stats.Ready && stats.MaxLiveKeys > 0 && stats.MaxReceipts > 0 && stats.MaxWALBytes > 0 &&
		stats.LiveKeys >= 0 && stats.LiveKeys <= stats.MaxLiveKeys &&
		stats.Receipts >= 0 && stats.Receipts <= stats.MaxReceipts &&
		stats.WALBytes >= 0 && stats.WALBytes <= stats.MaxWALBytes
}

// Ready reports whether the authenticated NekoDB store is accepting normal
// operations. It includes store readiness, unlike the transport-only Health
// operation.
func (db *Database) Ready(ctx context.Context) error {
	_, err := db.Readiness(ctx)
	return err
}

func (db *Database) Get(ctx context.Context, key string) ([]byte, bool, error) {
	response, err := db.do(ctx, v1.Request{Operation: "get", Namespace: db.namespace, Key: key})
	if err != nil {
		return nil, false, err
	}
	return append([]byte(nil), response.Value...), response.Found, nil
}

// Put requires a caller-stable idempotency key. The method never retries a
// failed request, because a transport failure can leave the commit result
// unknown. Resolve it by calling again with the same key and request data.
func (db *Database) Put(ctx context.Context, key string, value []byte, idempotencyKey string) (WriteResult, error) {
	response, err := db.do(ctx, v1.Request{Operation: "put", Namespace: db.namespace, Key: key,
		Value: append([]byte(nil), value...), IdempotencyKey: idempotencyKey})
	if err != nil {
		return WriteResult{}, err
	}
	return writeResult(response)
}

func profileTimezoneKey(guildID, userID string) (string, error) {
	if !profileScopePattern.MatchString(guildID) || !profileScopePattern.MatchString(userID) {
		return "", errors.New("invalid profile scope")
	}
	return "nekotori-profile/v1/" + guildID + "/" + userID + "/timezone", nil
}

// ProfileTimezone reads one user's guild-scoped IANA timezone preference.
func (db *Database) ProfileTimezone(ctx context.Context, guildID, userID string) (string, bool, error) {
	key, err := profileTimezoneKey(guildID, userID)
	if err != nil {
		return "", false, err
	}
	value, found, err := db.Get(ctx, key)
	if err != nil || !found {
		return "", found, err
	}
	zone := string(value)
	if len(zone) > 128 || strings.TrimSpace(zone) != zone || zone == "Local" {
		return "", false, ErrInvalidResponse
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return "", false, ErrInvalidResponse
	}
	return zone, true, nil
}

// SetProfileTimezone persists a validated IANA timezone using an idempotency
// key derived from the Discord message or interaction ID.
func (db *Database) SetProfileTimezone(ctx context.Context, guildID, userID, zone, requestID string) error {
	key, err := profileTimezoneKey(guildID, userID)
	if err != nil || requestID == "" || len(zone) > 128 || strings.TrimSpace(zone) != zone || zone == "Local" {
		return ErrInvalidResponse
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return ErrInvalidResponse
	}
	requestDigest := sha256.Sum256([]byte("profile-timezone/v1\x00" + requestID))
	_, err = db.Put(ctx, key, []byte(zone), "profile-timezone-"+hex.EncodeToString(requestDigest[:]))
	return err
}

func profileBirthdayKey(guildID, userID string) (string, error) {
	if !profileScopePattern.MatchString(guildID) || !profileScopePattern.MatchString(userID) {
		return "", errors.New("invalid profile scope")
	}
	return "nekotori-profile/v1/" + guildID + "/" + userID + "/birthday", nil
}

func validBirthdayMonthDay(value string) bool {
	if len(value) != len("01-02") {
		return false
	}
	date, err := time.Parse("2006-01-02", "2000-"+value)
	return err == nil && date.Format("01-02") == value
}

// ProfileBirthday reads an explicitly user-provided month/day only. No birth
// year or inferred age is stored.
func (db *Database) ProfileBirthday(ctx context.Context, guildID, userID string) (string, bool, error) {
	key, err := profileBirthdayKey(guildID, userID)
	if err != nil {
		return "", false, err
	}
	value, found, err := db.Get(ctx, key)
	if err != nil || !found {
		return "", found, err
	}
	date := string(value)
	if !validBirthdayMonthDay(date) {
		return "", false, ErrInvalidResponse
	}
	return date, true, nil
}

// SetProfileBirthday saves an explicitly supplied month/day using an
// interaction-derived, domain-separated idempotency key.
func (db *Database) SetProfileBirthday(ctx context.Context, guildID, userID, monthDay, requestID string) error {
	key, err := profileBirthdayKey(guildID, userID)
	if err != nil || requestID == "" || !validBirthdayMonthDay(monthDay) {
		return ErrInvalidResponse
	}
	requestDigest := sha256.Sum256([]byte("profile-birthday/v1\x00" + requestID))
	_, err = db.Put(ctx, key, []byte(monthDay), "profile-birthday-"+hex.EncodeToString(requestDigest[:]))
	return err
}

// ClearProfileBirthday removes only the calling user's guild-scoped birthday.
func (db *Database) ClearProfileBirthday(ctx context.Context, guildID, userID, requestID string) error {
	key, err := profileBirthdayKey(guildID, userID)
	if err != nil || requestID == "" {
		return ErrInvalidResponse
	}
	requestDigest := sha256.Sum256([]byte("profile-birthday-clear/v1\x00" + requestID))
	_, err = db.Delete(ctx, key, "profile-birthday-clear-"+hex.EncodeToString(requestDigest[:]))
	return err
}

func (db *Database) Delete(ctx context.Context, key, idempotencyKey string) (WriteResult, error) {
	response, err := db.do(ctx, v1.Request{Operation: "delete", Namespace: db.namespace, Key: key,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return WriteResult{}, err
	}
	return writeResult(response)
}

// ClaimDaily persists one guild-scoped reward through NekoDB's atomic economy
// operation. The caller supplies a stable Discord message/interaction ID.
func (db *Database) ClaimDaily(ctx context.Context, guildID, userID, idempotencyKey string) (DailyClaim, error) {
	result, err := db.executeCommand(ctx, "daily", guildID, userID, "", 0, idempotencyKey)
	if err != nil {
		return DailyClaim{}, err
	}
	if result.Daily == nil {
		return DailyClaim{}, ErrInvalidResponse
	}
	return DailyClaim{Reward: result.Daily.Reward, Balance: result.Daily.Balance,
		Streak: result.Daily.Streak, ClaimedAt: result.Daily.ClaimedAt, Duplicate: result.Duplicate}, nil
}

func (db *Database) Balance(ctx context.Context, guildID, userID string) (int64, error) {
	result, err := db.executeCommand(ctx, "balance", guildID, userID, "", 0, "")
	if err != nil {
		return 0, err
	}
	if result.Balance == nil {
		return 0, ErrInvalidResponse
	}
	return *result.Balance, nil
}

// Career executes a guild-scoped career profile, selection, or practice request.
// Mutations use the Discord interaction or message ID as a durable idempotency key.
func (db *Database) Career(ctx context.Context, guildID, userID, action, careerCode, activity, requestID string) (v1.CareerProfile, *v1.CareerResult, bool, error) {
	if db == nil || ctx == nil || !validDiscordID(guildID) || !validDiscordID(userID) ||
		(action != "profile" && action != "select" && action != "practice") ||
		(action == "profile" && (careerCode != "" || activity != "" || requestID != "")) ||
		(action == "select" && (!validCatalogID(careerCode) || activity != "" || !validDiscordID(requestID))) ||
		(action == "practice" && (careerCode != "" || !validCatalogID(activity) || !validDiscordID(requestID))) {
		return v1.CareerProfile{}, nil, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "career",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, CareerAction: action, CareerCode: careerCode,
		CareerActivity: activity, IdempotencyKey: requestID})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) {
			switch remote.Code {
			case "CAREER_NOT_SELECTED":
				return v1.CareerProfile{}, nil, false, ErrCareerNotSelected
			case "CAREER_ACTION_LOCKED":
				return v1.CareerProfile{}, nil, false, ErrCareerActionLocked
			}
		}
		return v1.CareerProfile{}, nil, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "career" || result.Kind != "economy.career.v1" {
		return v1.CareerProfile{}, nil, false, ErrInvalidResponse
	}
	if action == "profile" {
		profile := result.CareerProfile
		if profile == nil || result.Career != nil || profile.GuildID != guildID || profile.UserID != userID || len(profile.Careers) == 0 || len(profile.Careers) > 3 {
			return v1.CareerProfile{}, nil, false, ErrInvalidResponse
		}
		seenTracks := make(map[string]bool, len(profile.Careers))
		selectedFound := profile.SelectedCode == ""
		for _, track := range profile.Careers {
			if !validCatalogID(track.Code) || seenTracks[track.Code] || !validCareerDisplay(track.Name) || track.Experience < 0 ||
				track.Level == 0 || len(track.Actions) == 0 || len(track.Actions) > 8 || track.Selected != (track.Code == profile.SelectedCode) {
				return v1.CareerProfile{}, nil, false, ErrInvalidResponse
			}
			seenTracks[track.Code] = true
			selectedFound = selectedFound || track.Selected
			seenActions := make(map[string]bool, len(track.Actions))
			for actionIndex := range track.Actions {
				configured := &track.Actions[actionIndex]
				if configured.RequiredLevel == 0 {
					configured.RequiredLevel = 1
				}
				if configured.RequiredItemID == "" {
					configured.ItemEquipped = true
				}
				requiredPrerequisites := make(map[v1.CareerPrerequisite]struct{}, len(configured.Prerequisites))
				for _, prerequisite := range configured.Prerequisites {
					if !validCatalogID(prerequisite.CareerCode) || !validCatalogID(prerequisite.ActionCode) ||
						(prerequisite.CareerCode == track.Code && prerequisite.ActionCode == configured.Code) {
						return v1.CareerProfile{}, nil, false, ErrInvalidResponse
					}
					if _, duplicate := requiredPrerequisites[prerequisite]; duplicate {
						return v1.CareerProfile{}, nil, false, ErrInvalidResponse
					}
					requiredPrerequisites[prerequisite] = struct{}{}
				}
				if len(configured.Prerequisites) > 8 || len(configured.MissingPrerequisites) > 8 {
					return v1.CareerProfile{}, nil, false, ErrInvalidResponse
				}
				missingPrerequisites := make(map[v1.CareerPrerequisite]struct{}, len(configured.MissingPrerequisites))
				for _, prerequisite := range configured.MissingPrerequisites {
					if _, required := requiredPrerequisites[prerequisite]; !required {
						return v1.CareerProfile{}, nil, false, ErrInvalidResponse
					}
					if _, duplicate := missingPrerequisites[prerequisite]; duplicate {
						return v1.CareerProfile{}, nil, false, ErrInvalidResponse
					}
					missingPrerequisites[prerequisite] = struct{}{}
				}
				if len(configured.Prerequisites) == 0 {
					if len(configured.MissingPrerequisites) != 0 {
						return v1.CareerProfile{}, nil, false, ErrInvalidResponse
					}
					configured.PrerequisitesMet = true
				} else if configured.PrerequisitesMet != (len(configured.MissingPrerequisites) == 0) {
					return v1.CareerProfile{}, nil, false, ErrInvalidResponse
				}
				unlocked := track.Level >= configured.RequiredLevel && configured.ItemEquipped && configured.PrerequisitesMet
				if !validCatalogID(configured.Code) || seenActions[configured.Code] || !validCareerDisplay(configured.Name) || configured.Experience <= 0 || configured.Reward < 0 ||
					configured.RequiredLevel > 1_000_000 || (configured.RequiredItemID != "" && !validCatalogID(configured.RequiredItemID)) ||
					configured.Unlocked != unlocked ||
					configured.CooldownMS < int64(time.Minute/time.Millisecond) || configured.CooldownRemainingMS < 0 ||
					configured.CooldownRemainingMS > configured.CooldownMS ||
					configured.Available && (!track.Selected || !configured.Unlocked) {
					return v1.CareerProfile{}, nil, false, ErrInvalidResponse
				}
				seenActions[configured.Code] = true
			}
		}
		if err := validateCareerPrerequisiteGraph(profile); err != nil {
			return v1.CareerProfile{}, nil, false, err
		}
		if !selectedFound {
			return v1.CareerProfile{}, nil, false, ErrInvalidResponse
		}
		return *profile, nil, result.Duplicate, nil
	}
	career := result.Career
	if career == nil || result.CareerProfile != nil || career.GuildID != guildID || career.UserID != userID ||
		!validCatalogID(career.CareerCode) || !validCareerDisplay(career.CareerName) || career.CompletedAt.IsZero() || career.DefinitionVersion == 0 {
		return v1.CareerProfile{}, nil, false, ErrInvalidResponse
	}
	if action == "select" && (career.CareerCode != careerCode || career.ActionCode != "" || career.Reward != 0) ||
		action == "practice" && (career.ActionCode != activity || !validCareerDisplay(career.ActionName) ||
			career.ExperienceAwarded <= 0 || career.ExperienceTotal < career.ExperienceAwarded || career.Level == 0 || career.Reward < 0 || career.Balance < 0) {
		return v1.CareerProfile{}, nil, false, ErrInvalidResponse
	}
	return v1.CareerProfile{}, career, result.Duplicate, nil
}

func validCareerDisplay(value string) bool {
	return len(value) > 0 && len(value) <= 64 && utf8.ValidString(value) && !strings.ContainsAny(value, "@<>") &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func validateCareerPrerequisiteGraph(profile *v1.CareerProfile) error {
	actions := make(map[v1.CareerPrerequisite]struct{})
	for _, track := range profile.Careers {
		for _, action := range track.Actions {
			actions[v1.CareerPrerequisite{CareerCode: track.Code, ActionCode: action.Code}] = struct{}{}
		}
	}
	dependencies := make(map[v1.CareerPrerequisite][]v1.CareerPrerequisite)
	for _, track := range profile.Careers {
		for _, action := range track.Actions {
			target := v1.CareerPrerequisite{CareerCode: track.Code, ActionCode: action.Code}
			for _, prerequisite := range action.Prerequisites {
				if _, exists := actions[prerequisite]; !exists {
					return ErrInvalidResponse
				}
				dependencies[target] = append(dependencies[target], prerequisite)
			}
		}
	}
	states := make(map[v1.CareerPrerequisite]uint8, len(actions))
	var visit func(v1.CareerPrerequisite) bool
	visit = func(target v1.CareerPrerequisite) bool {
		switch states[target] {
		case 1:
			return false
		case 2:
			return true
		}
		states[target] = 1
		for _, prerequisite := range dependencies[target] {
			if !visit(prerequisite) {
				return false
			}
		}
		states[target] = 2
		return true
	}
	for action := range actions {
		if !visit(action) {
			return ErrInvalidResponse
		}
	}
	return nil
}

// HistoryPage reads one bounded newest-first page of the caller's wallet ledger.
func (db *Database) HistoryPage(ctx context.Context, guildID, userID, cursor string, limit int) (catalog.EconomyHistoryPage, error) {
	if db == nil || ctx == nil || !validDiscordID(guildID) || !validDiscordID(userID) || len(cursor) > 256 || limit < 1 || limit > 19 {
		return catalog.EconomyHistoryPage{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "economy-history", Namespace: db.namespace, GuildID: guildID,
		UserID: userID, Key: cursor, Limit: limit})
	if err != nil {
		return catalog.EconomyHistoryPage{}, err
	}
	if response.EconomyHistory == nil || len(response.EconomyHistory.Entries) > limit ||
		response.EconomyHistory.More != (response.EconomyHistory.NextCursor != "") ||
		response.EconomyHistory.More && len(response.EconomyHistory.Entries) == 0 {
		return catalog.EconomyHistoryPage{}, fmt.Errorf("%w: invalid economy history page", ErrInvalidResponse)
	}
	page := catalog.EconomyHistoryPage{Entries: make([]catalog.EconomyLedgerEntry, len(response.EconomyHistory.Entries)),
		NextCursor: response.EconomyHistory.NextCursor, More: response.EconomyHistory.More}
	for i, entry := range response.EconomyHistory.Entries {
		reason := ""
		switch {
		case entry.Sequence == 0 || !validLedgerEntryID(entry.ID) || !validLedgerReference(entry.Kind, entry.Reference) || entry.GuildID != guildID ||
			entry.UserID != userID || entry.WalletBalance < 0 || entry.BankBalance < 0 || entry.OccurredAt.IsZero() ||
			!validHistoryKind(entry.Kind):
			reason = "identity or required field"
		case entry.WalletDelta == 0 && entry.Kind != "market-list" && entry.Kind != "market-cancel":
			reason = "zero wallet delta"
		case (entry.Kind == "transfer" || entry.Kind == "robbery") != (entry.CounterpartyID != "") ||
			(entry.CounterpartyID != "" && (!validDiscordID(entry.CounterpartyID) || entry.CounterpartyID == userID)):
			reason = "transfer counterparty"
		case entry.Kind != "bank" && entry.BankDelta != 0:
			reason = "unexpected bank delta"
		case i > 0 && page.Entries[i-1].Sequence <= entry.Sequence:
			reason = "sequence ordering"
		}
		if reason != "" {
			return catalog.EconomyHistoryPage{}, fmt.Errorf("%w: invalid economy history entry (%s)", ErrInvalidResponse, reason)
		}
		page.Entries[i] = catalog.EconomyLedgerEntry{Sequence: entry.Sequence, ID: entry.ID, GuildID: entry.GuildID,
			UserID: entry.UserID, Kind: entry.Kind, WalletDelta: entry.WalletDelta, BankDelta: entry.BankDelta,
			WalletBalance: entry.WalletBalance, BankBalance: entry.BankBalance, CounterpartyID: entry.CounterpartyID,
			Reference: entry.Reference, OccurredAt: entry.OccurredAt}
	}
	return page, nil
}

func validLedgerReference(kind, value string) bool {
	if validDigest(value) {
		return true
	}
	return (kind == "company-found" || kind == "company-revenue" || kind == "company-upgrade") &&
		stockAssetIDPattern.MatchString(value)
}

// ReconcileWallet checks the complete bounded ledger for one guild wallet and
// returns aggregate evidence without returning transaction references.
func (db *Database) ReconcileWallet(ctx context.Context, guildID, userID string) (v1.EconomyAudit, error) {
	if db == nil || db.client == nil || ctx == nil || !validDiscordID(guildID) || !validDiscordID(userID) {
		return v1.EconomyAudit{}, ErrInvalidResponse
	}
	requestID, err := newRequestID()
	if err != nil {
		return v1.EconomyAudit{}, err
	}
	response, err := db.client.Do(ctx, v1.Request{Version: v1.Version, RequestID: requestID,
		Operation: "economy-reconcile", Namespace: db.namespace, GuildID: guildID, UserID: userID})
	if err != nil {
		return v1.EconomyAudit{}, err
	}
	if response.EconomyAudit == nil || response.EconomyAudit.GuildID != guildID || response.EconomyAudit.UserID != userID ||
		response.EconomyAudit.LedgerEntries > v1.MaxEconomyAuditEntries ||
		(response.OK && !response.EconomyAudit.Consistent) || (!response.OK && response.EconomyAudit.Consistent) {
		return v1.EconomyAudit{}, ErrInvalidResponse
	}
	if !response.OK {
		return *response.EconomyAudit, &RemoteError{Code: response.Code}
	}
	return *response.EconomyAudit, nil
}

func validDigest(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func validLedgerEntryID(value string) bool {
	if validDigest(value) {
		return true
	}
	base, suffix, found := strings.Cut(value, ":")
	return found && validDigest(base) && (suffix == "buyer" || suffix == "seller")
}

func validHistoryKind(value string) bool {
	switch value {
	case "daily", "reward", "career", "purchase", "refund", "transfer", "robbery", "bank", "slots", "adjustment",
		"stock-buy", "stock-sell", "stock-dividend", "crypto-buy", "crypto-sell", "market-list", "market-cancel",
		"market-buy", "market-sale", "loan-borrow", "loan-repay", "work-upgrade", "bounty-escrow", "bounty-award",
		"bounty-release", "giveaway-escrow", "giveaway-award", "giveaway-release", "company-found", "company-revenue",
		"company-upgrade", "property-purchase", "property-income", "mining-rig-buy", "mining-electricity", "achievement-reward":
		return true
	default:
		return false
	}
}

// Profile reads one user's guild-scoped Neko Coins profile from NekoDB.
func (db *Database) Profile(ctx context.Context, guildID, userID string) (int64, uint64, error) {
	result, err := db.executeCommand(ctx, "profile", guildID, userID, "", 0, "")
	if err != nil {
		return 0, 0, err
	}
	if result.Profile == nil || result.Profile.GuildID != guildID || result.Profile.UserID != userID {
		return 0, 0, ErrInvalidResponse
	}
	return result.Profile.Balance, result.Profile.DailyStreak, nil
}

// FullProfile reads the complete typed profile, including configured prestige count, in one NekoDB snapshot.
func (db *Database) FullProfile(ctx context.Context, guildID, userID string) (v1.ProfileResult, error) {
	if guildID == "" || userID == "" {
		return v1.ProfileResult{}, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, "profile", guildID, userID, "", 0, "")
	if err != nil {
		return v1.ProfileResult{}, err
	}
	if result.Profile == nil || result.Profile.GuildID != guildID || result.Profile.UserID != userID ||
		result.Profile.Balance < 0 || result.Profile.BankBalance < 0 || result.Profile.Experience < 0 || result.Profile.Level < 1 {
		return v1.ProfileResult{}, ErrInvalidResponse
	}
	return *result.Profile, nil
}

// Progress reads wallet, streak, XP, and level from one consistent profile view.
func (db *Database) Progress(ctx context.Context, guildID, userID string) (int64, uint64, int64, uint64, error) {
	result, err := db.executeCommand(ctx, "profile", guildID, userID, "", 0, "")
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if result.Profile == nil || result.Profile.GuildID != guildID || result.Profile.UserID != userID ||
		result.Profile.Experience < 0 || result.Profile.Level < 1 {
		return 0, 0, 0, 0, ErrInvalidResponse
	}
	return result.Profile.Balance, result.Profile.DailyStreak, result.Profile.Experience, result.Profile.Level, nil
}

// BankProgress reads the wallet, bank, streak, XP, and level from one consistent profile.
func (db *Database) BankProgress(ctx context.Context, guildID, userID string) (int64, int64, uint64, int64, uint64, error) {
	result, err := db.executeCommand(ctx, "profile", guildID, userID, "", 0, "")
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	if result.Profile == nil || result.Profile.GuildID != guildID || result.Profile.UserID != userID ||
		result.Profile.Balance < 0 || result.Profile.BankBalance < 0 || result.Profile.Experience < 0 || result.Profile.Level < 1 {
		return 0, 0, 0, 0, 0, ErrInvalidResponse
	}
	return result.Profile.Balance, result.Profile.BankBalance, result.Profile.DailyStreak,
		result.Profile.Experience, result.Profile.Level, nil
}

// Experience records one eligible guild message as an idempotent XP event.
func (db *Database) Experience(ctx context.Context, guildID, userID, eventID string) (int64, uint64, bool, error) {
	result, err := db.executeCommand(ctx, "experience", guildID, userID, "", 0, eventID)
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && (remote.Code == "NOT_FOUND" || remote.Code == "DISABLED") {
			return 0, 0, false, ErrExperienceNotConfigured
		}
		return 0, 0, false, err
	}
	if result.Experience == nil || result.Experience.GuildID != guildID || result.Experience.UserID != userID ||
		result.Experience.Amount <= 0 || result.Experience.Total < result.Experience.Amount || result.Experience.Level < 1 {
		return 0, 0, false, ErrInvalidResponse
	}
	return result.Experience.Total, result.Experience.Level, result.Duplicate, nil
}

// Transfer moves Neko Coins atomically within one guild. The idempotency
// key must remain stable when resolving a network outcome.
func (db *Database) Transfer(ctx context.Context, guildID, senderID, recipientID string, amount int64, idempotencyKey string) (int64, int64, bool, error) {
	result, err := db.executeCommand(ctx, "pay", guildID, senderID, recipientID, amount, idempotencyKey)
	if err != nil {
		return 0, 0, false, err
	}
	if result.Transfer == nil {
		return 0, 0, false, ErrInvalidResponse
	}
	return result.Transfer.SenderBalance, result.Transfer.RecipientBalance, result.Duplicate, nil
}

// Rob performs a configured, guild-scoped NekoDB robbery attempt. Reuse the
// idempotency key after uncertain transport outcomes to retrieve the result.
func (db *Database) Rob(ctx context.Context, guildID, actorID, targetID, idempotencyKey string) (v1.RobResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(actorID) || !validDiscordID(targetID) || actorID == targetID ||
		idempotencyKey == "" || len(idempotencyKey) > 128 {
		return v1.RobResult{}, false, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, "rob", guildID, actorID, targetID, 0, idempotencyKey)
	if err != nil {
		return v1.RobResult{}, false, err
	}
	rob := result.Rob
	if result.Kind != "economy.rob.v1" || rob == nil || rob.GuildID != guildID || rob.ActorID != actorID ||
		rob.TargetID != targetID || rob.Amount < 0 || rob.ActorBalance < 0 || rob.TargetBalance < 0 ||
		rob.AttemptedAt.IsZero() || rob.DefinitionVersion == 0 || rob.Succeeded != (rob.Amount > 0) {
		return v1.RobResult{}, false, ErrInvalidResponse
	}
	return *rob, result.Duplicate, nil
}

// Bank moves Neko Coins between the wallet and guild bank through one durable NekoDB command.
func (db *Database) Bank(ctx context.Context, guildID, userID, action string, amount int64, idempotencyKey string) (int64, int64, bool, error) {
	if (action != "deposit" && action != "withdraw") || amount <= 0 || idempotencyKey == "" {
		return 0, 0, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "bank", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, BankAction: action, Amount: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "INSUFFICIENT_FUNDS" {
			return 0, 0, false, ErrInsufficientFunds
		}
		return 0, 0, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "bank" ||
		response.CommandResult.Kind != "economy.bank.v1" || response.CommandResult.Bank == nil {
		return 0, 0, false, ErrInvalidResponse
	}
	bank := response.CommandResult.Bank
	if bank.Action != action || bank.GuildID != guildID || bank.UserID != userID || bank.Amount != amount ||
		bank.WalletBalance < 0 || bank.BankBalance < 0 || bank.DefinitionVersion == 0 || bank.TransactedAt.IsZero() {
		return 0, 0, false, ErrInvalidResponse
	}
	return bank.WalletBalance, bank.BankBalance, response.CommandResult.Duplicate, nil
}

// Loan performs a guild-scoped status read, borrow, or repayment through NekoDB.
// Mutating requests use the Discord interaction ID as their durable idempotency key.
func (db *Database) Loan(ctx context.Context, guildID, userID, action string, amount int64,
	requestID, idempotencyKey string) (v1.LoanResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		idempotencyKey == "" || len(idempotencyKey) > 128 {
		return v1.LoanResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if amount != 0 {
			return v1.LoanResult{}, false, ErrInvalidResponse
		}
	case "borrow", "repay":
		if amount <= 0 {
			return v1.LoanResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.LoanResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "loan",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, LoanAction: action, Amount: amount,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.LoanResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "loan" ||
		response.CommandResult.Kind != "economy.loan.v1" || response.CommandResult.Loan == nil {
		return v1.LoanResult{}, false, ErrInvalidResponse
	}
	loan := response.CommandResult.Loan
	if loan.Action != action || loan.GuildID != guildID || loan.UserID != userID || loan.DebtBalance < 0 || loan.WalletBalance < 0 {
		return v1.LoanResult{}, false, ErrInvalidResponse
	}
	if action == "status" {
		if loan.Amount != 0 || loan.Fee != 0 || !loan.TransactedAt.IsZero() {
			return v1.LoanResult{}, false, ErrInvalidResponse
		}
	} else if loan.Amount != amount || loan.Fee < 0 || loan.TransactedAt.IsZero() || loan.DefinitionVersion == 0 ||
		(action == "repay" && loan.Fee != 0) {
		return v1.LoanResult{}, false, ErrInvalidResponse
	}
	return *loan, response.CommandResult.Duplicate, nil
}

// Bounty reads or mutates a guild-scoped, escrow-backed task reward in NekoDB.
// Mutations are durably idempotent and status/list requests are read-only.
func (db *Database) Bounty(ctx context.Context, guildID, userID, action, bountyID, description string, amount int64,
	requestID, idempotencyKey string) (v1.BountyResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		len(bountyID) > 16 || len(description) > 240 {
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	mutating := action != "list" && action != "status"
	if mutating && (idempotencyKey == "" || len(idempotencyKey) > 128) || !mutating && idempotencyKey != "" {
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "list":
		if bountyID != "" || description != "" || amount != 0 {
			return v1.BountyResult{}, false, ErrInvalidResponse
		}
	case "status":
		if !validBountyID(bountyID) || description != "" || amount != 0 {
			return v1.BountyResult{}, false, ErrInvalidResponse
		}
	case "create":
		if bountyID != "" || !validBountyDescription(description) || amount <= 0 {
			return v1.BountyResult{}, false, ErrInvalidResponse
		}
	case "claim", "approve", "decline", "cancel":
		if !validBountyID(bountyID) || description != "" || amount != 0 {
			return v1.BountyResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "bounty",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, BountyAction: action, BountyID: bountyID,
		BountyDescription: description, Amount: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.BountyResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "bounty" ||
		response.CommandResult.Kind != "economy.bounty.v1" || response.CommandResult.Bounty == nil {
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Bounty
	if result.Action != action || result.GuildID != guildID || len(result.Bounties) > 20 {
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	if action == "list" {
		for _, item := range result.Bounties {
			if !validBountySummary(item, guildID) || item.State != "open" && item.State != "claimed" {
				return v1.BountyResult{}, false, ErrInvalidResponse
			}
		}
	} else if !validBountySummary(*result, guildID) {
		return v1.BountyResult{}, false, ErrInvalidResponse
	}
	return *result, response.CommandResult.Duplicate, nil
}

// Giveaway executes one guild-scoped, escrow-backed NekoCoin drawing through
// NekoDB. Mutations require stable idempotency keys; list and status are reads.
func (db *Database) Giveaway(ctx context.Context, guildID, userID, action, giveawayID, title string, amount int64,
	requestID, idempotencyKey string) (v1.GiveawayResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		len(giveawayID) > 16 || len(title) > 160 {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	mutating := action != "list" && action != "status"
	if mutating && (idempotencyKey == "" || len(idempotencyKey) > 128) || !mutating && idempotencyKey != "" {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "list":
		if giveawayID != "" || title != "" || amount != 0 {
			return v1.GiveawayResult{}, false, ErrInvalidResponse
		}
	case "status":
		if !validBountyID(giveawayID) || title != "" || amount != 0 {
			return v1.GiveawayResult{}, false, ErrInvalidResponse
		}
	case "create":
		if giveawayID != "" || !validGiveawayTitle(title) || amount <= 0 {
			return v1.GiveawayResult{}, false, ErrInvalidResponse
		}
	case "enter", "end", "cancel":
		if !validBountyID(giveawayID) || title != "" || amount != 0 {
			return v1.GiveawayResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "giveaway",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, GiveawayAction: action, GiveawayID: giveawayID,
		GiveawayTitle: title, Amount: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.GiveawayResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "giveaway" ||
		response.CommandResult.Kind != "economy.giveaway.v1" || response.CommandResult.Giveaway == nil {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Giveaway
	if result.Action != action || result.GuildID != guildID || len(result.Giveaways) > 20 {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	if action == "list" {
		for _, item := range result.Giveaways {
			if !validGiveawaySummary(item, guildID) || item.State != "open" {
				return v1.GiveawayResult{}, false, ErrInvalidResponse
			}
		}
	} else if !validGiveawaySummary(*result, guildID) {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	if action == "create" && (result.CreatorID != userID || result.Reward != amount || result.State != "open") ||
		action == "enter" && (result.State != "open" || result.Participants == 0) ||
		action == "end" && (result.State != "complete" || result.Participants > 0 && result.WinnerID == "") ||
		action == "cancel" && result.State != "cancelled" {
		return v1.GiveawayResult{}, false, ErrInvalidResponse
	}
	return *result, response.CommandResult.Duplicate, nil
}

func validGiveawayTitle(title string) bool {
	if strings.TrimSpace(title) != title || title == "" || len(title) > 160 || !utf8.ValidString(title) {
		return false
	}
	for _, r := range title {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validGiveawaySummary(item v1.GiveawayResult, guildID string) bool {
	return item.GuildID == guildID && validBountyID(item.GiveawayID) && validDiscordID(item.CreatorID) &&
		validGiveawayTitle(item.Title) && item.Reward > 0 && item.Reward <= 1_000_000_000 &&
		item.Participants <= 5000 && !item.UpdatedAt.IsZero() && item.DefinitionVersion > 0 &&
		(item.State == "open" || item.State == "complete" || item.State == "cancelled") &&
		(item.WinnerID == "" || validDiscordID(item.WinnerID)) &&
		(item.State != "complete" || item.Participants == 0 && item.WinnerID == "" || item.Participants > 0 && item.WinnerID != "") &&
		(item.State == "complete" || item.WinnerID == "")
}

// Upgrade reads or buys a guild-scoped work-reward upgrade. Purchases use a
// stable idempotency key so an uncertain response can be safely retried.
func (db *Database) Upgrade(ctx context.Context, guildID, userID, action, requestID, idempotencyKey string) (v1.UpgradeResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.UpgradeResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if idempotencyKey != "" {
			return v1.UpgradeResult{}, false, ErrInvalidResponse
		}
	case "buy":
		if idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.UpgradeResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.UpgradeResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "upgrade",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, UpgradeAction: action, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.UpgradeResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "upgrade" ||
		response.CommandResult.Kind != "economy.upgrade.v1" || response.CommandResult.Upgrade == nil {
		return v1.UpgradeResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Upgrade
	if result.Action != action || result.GuildID != guildID || result.UserID != userID || result.Level > result.MaxLevel ||
		result.MaxLevel == 0 || result.BonusPerLevelBPS == 0 || result.BonusPerLevelBPS > 1_000 ||
		result.Balance < 0 || result.TransactedAt.IsZero() || result.DefinitionVersion == 0 {
		return v1.UpgradeResult{}, false, ErrInvalidResponse
	}
	if action == "status" {
		if result.Cost != 0 || result.Level < result.MaxLevel && result.NextCost <= 0 ||
			result.Level == result.MaxLevel && result.NextCost != 0 {
			return v1.UpgradeResult{}, false, ErrInvalidResponse
		}
	} else if result.Level == 0 || result.Cost <= 0 || result.NextCost < 0 ||
		(result.Level < result.MaxLevel && result.NextCost <= 0) || (result.Level == result.MaxLevel && result.NextCost != 0) {
		return v1.UpgradeResult{}, false, ErrInvalidResponse
	}
	return *result, response.CommandResult.Duplicate, nil
}

// Company performs a persistent guild-scoped virtual company operation.
func (db *Database) Company(ctx context.Context, guildID, userID, action, name, requestID, idempotencyKey string) (v1.CompanyResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.CompanyResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if name != "" || idempotencyKey != "" {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "found", "rename":
		if strings.TrimSpace(name) == "" || len(name) > 192 || utf8.RuneCountInString(strings.TrimSpace(name)) > 48 ||
			strings.ContainsAny(name, "\r\n\x00") || !utf8.ValidString(name) || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "collect":
		if name != "" || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "upgrade":
		if name != "" || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.CompanyResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "firma",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, CompanyAction: action, CompanyName: name,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.CompanyResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "firma" ||
		response.CommandResult.Kind != "economy.company.v1" || response.CommandResult.Company == nil {
		return v1.CompanyResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Company
	if result.Action != action || result.GuildID != guildID || result.OwnerID != userID || result.Name == "" ||
		result.Balance < 0 || result.FoundedAt.IsZero() || result.DefinitionVersion == 0 || result.NextCollectionAt.IsZero() {
		return v1.CompanyResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if result.FoundingCost != 0 || result.Revenue != 0 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "found":
		if result.Name != strings.TrimSpace(name) || result.FoundingCost <= 0 || result.Revenue != 0 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "rename":
		if result.Name != strings.TrimSpace(name) || result.FoundingCost != 0 || result.Revenue != 0 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "collect":
		if result.FoundingCost != 0 || result.Revenue <= 0 || result.LastCollectedAt.IsZero() {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	case "upgrade":
		if result.FoundingCost != 0 || result.Revenue != 0 || result.UpgradeCost <= 0 || result.DailyRevenue <= 0 || result.Level == 0 {
			return v1.CompanyResult{}, false, ErrInvalidResponse
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

// CompanyPortfolio performs a typed operation against the configured bounded
// company catalog. Legacy single-company operations remain available through
// Company and are not migrated by this adapter.
func (db *Database) CompanyPortfolio(ctx context.Context, guildID, userID, action, companyID, name, requestID,
	idempotencyKey string) (v1.CompanyPortfolioResult, bool, error) {
	if db == nil || ctx == nil || !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		(companyID != "" && !stockAssetIDPattern.MatchString(companyID)) || len(name) > 256 || !utf8.ValidString(name) ||
		strings.ContainsAny(name, "\r\n\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "catalog":
		if companyID != "" || name != "" || idempotencyKey != "" {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "status":
		if name != "" || idempotencyKey != "" {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "found", "rename":
		if companyID == "" || !validCompanyPortfolioName(name) || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "collect", "upgrade":
		if companyID == "" || name != "" || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "firma",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, CompanyAction: action, CompanyID: companyID,
		CompanyName: name, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.CompanyPortfolioResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "firma" ||
		response.CommandResult.Kind != "economy.company.v1" || response.CommandResult.CompanyPortfolio == nil {
		return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.CompanyPortfolio
	expectedAction := action
	if action == "catalog" {
		expectedAction = "status"
	}
	if result.Action != expectedAction || result.GuildID != guildID || result.OwnerID != userID || result.CompanyID != companyID ||
		result.Balance < 0 || result.FoundingCost < 0 || result.Revenue < 0 || result.UpgradeCost < 0 ||
		result.DefinitionVersion == 0 || len(result.Assets) == 0 || len(result.Assets) > 16 {
		return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
	}
	for i, asset := range result.Assets {
		if !stockAssetIDPattern.MatchString(asset.ID) || !validCompanyPortfolioName(asset.Name) || asset.FoundingCost <= 0 ||
			asset.DailyRevenue <= 0 || asset.Level > 50 || asset.NextUpgradeCost < 0 ||
			asset.Owned != !asset.FoundedAt.IsZero() || (asset.Owned && (!validCompanyPortfolioName(asset.CompanyName) ||
			asset.NextCollectionAt.IsZero() || (!asset.LastCollectedAt.IsZero() && asset.LastCollectedAt.Before(asset.FoundedAt)))) ||
			(!asset.Owned && (!asset.LastCollectedAt.IsZero() || !asset.NextCollectionAt.IsZero() || asset.CompanyName != "")) ||
			(i > 0 && result.Assets[i-1].ID >= asset.ID) {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	}
	if action == "found" || action == "rename" || action == "collect" || action == "upgrade" {
		if len(result.Assets) != 1 || !result.Assets[0].Owned {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	}
	switch action {
	case "found":
		if result.CompanyName != name || result.FoundingCost <= 0 || result.Revenue != 0 {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "rename":
		if result.CompanyName != name || result.FoundingCost != 0 || result.Revenue != 0 {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "collect":
		if result.FoundingCost != 0 || result.Revenue <= 0 || result.Assets[0].LastCollectedAt.IsZero() {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "upgrade":
		if result.FoundingCost != 0 || result.Revenue != 0 || result.UpgradeCost <= 0 {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "status", "catalog":
		if result.FoundingCost != 0 || result.Revenue != 0 || (companyID != "" && len(result.Assets) != 1) {
			return v1.CompanyPortfolioResult{}, false, ErrInvalidResponse
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

func validCompanyPortfolioName(value string) bool {
	return utf8.ValidString(value) && value != "" && utf8.RuneCountInString(value) <= 48 &&
		strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00") &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

// Property performs a persistent guild-scoped virtual property operation.
func (db *Database) Property(ctx context.Context, guildID, userID, action, requestID, idempotencyKey string) (v1.PropertyResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.PropertyResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if idempotencyKey != "" {
			return v1.PropertyResult{}, false, ErrInvalidResponse
		}
	case "buy", "collect":
		if idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.PropertyResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.PropertyResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "immobilie",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, PropertyAction: action, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.PropertyResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "immobilie" ||
		response.CommandResult.Kind != "economy.property.v1" || response.CommandResult.Property == nil {
		return v1.PropertyResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Property
	if result.Action != action || result.GuildID != guildID || result.OwnerID != userID || result.Balance < 0 ||
		result.PurchasedAt.IsZero() || result.NextCollectionAt.IsZero() || result.DefinitionVersion == 0 {
		return v1.PropertyResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if result.PurchaseCost != 0 || result.Income != 0 {
			return v1.PropertyResult{}, false, ErrInvalidResponse
		}
	case "buy":
		if result.PurchaseCost <= 0 || result.Income != 0 {
			return v1.PropertyResult{}, false, ErrInvalidResponse
		}
	case "collect":
		if result.PurchaseCost != 0 || result.Income <= 0 || result.LastCollectedAt.IsZero() {
			return v1.PropertyResult{}, false, ErrInvalidResponse
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

// PropertyPortfolio performs a typed operation against the configured virtual
// property catalog. It fails closed if the server does not return the portfolio
// contract, so a property ID can never be silently treated as a legacy purchase.
func (db *Database) PropertyPortfolio(ctx context.Context, guildID, userID, action, propertyID, requestID, idempotencyKey string) (v1.PropertyPortfolioResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		(propertyID != "" && !stockAssetIDPattern.MatchString(propertyID)) {
		return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status", "catalog":
		if idempotencyKey != "" {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
	case "buy", "collect":
		if propertyID == "" || idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "immobilie",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, PropertyAction: action, PropertyID: propertyID,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.PropertyPortfolioResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "immobilie" ||
		response.CommandResult.Kind != "economy.property.v1" || response.CommandResult.PropertyPortfolio == nil {
		return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.PropertyPortfolio
	expectedAction := action
	if action == "catalog" {
		expectedAction = "status"
	}
	if result.Action != expectedAction || result.GuildID != guildID || result.OwnerID != userID || result.Balance < 0 ||
		result.DefinitionVersion == 0 || len(result.Assets) > 16 ||
		result.PropertyID != propertyID {
		return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
	}
	seen := make(map[string]struct{}, len(result.Assets))
	for _, asset := range result.Assets {
		if !stockAssetIDPattern.MatchString(asset.ID) || !validCatalogLabel(asset.Name) || asset.PurchaseCost <= 0 ||
			asset.PurchaseCost > 1_000_000_000 || asset.DailyIncome <= 0 || asset.DailyIncome > 1_000_000_000 {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
		if _, ok := seen[asset.ID]; ok {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
		seen[asset.ID] = struct{}{}
		if asset.Owned && (asset.PurchasedAt.IsZero() || asset.NextCollectionAt.IsZero() ||
			!asset.LastCollectedAt.IsZero() && asset.LastCollectedAt.Before(asset.PurchasedAt)) {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
	}
	if action == "status" || action == "catalog" {
		if propertyID != "" && len(result.Assets) != 1 || propertyID == "" && len(result.Assets) == 0 || result.PurchaseCost != 0 || result.Income != 0 {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
	} else {
		if len(result.Assets) != 1 || result.Assets[0].ID != propertyID || !result.Assets[0].Owned {
			return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
		}
		switch action {
		case "buy":
			if result.PurchaseCost <= 0 || result.PurchaseCost != result.Assets[0].PurchaseCost || result.Income != 0 {
				return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
			}
		case "collect":
			if result.PurchaseCost != 0 || result.Income <= 0 || result.Income != result.Assets[0].DailyIncome ||
				result.Assets[0].LastCollectedAt.IsZero() {
				return v1.PropertyPortfolioResult{}, false, ErrInvalidResponse
			}
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

// MiningRig delegates virtual rig operations to NekoDB's atomic command engine.
func (db *Database) MiningRig(ctx context.Context, guildID, userID, action, requestID, idempotencyKey string) (v1.MiningRigResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.MiningRigResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if idempotencyKey != "" {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	case "build", "power", "collect":
		if idempotencyKey == "" || len(idempotencyKey) > 128 {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	default:
		return v1.MiningRigResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "rig",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, MiningRigAction: action, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.MiningRigResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "rig" ||
		response.CommandResult.Kind != "economy.mining-rig.v1" || response.CommandResult.MiningRig == nil {
		return v1.MiningRigResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.MiningRig
	if result.Action != action || result.GuildID != guildID || result.OwnerID != userID || !validNekoAssetID(result.AssetID) ||
		result.AssetBalance < 0 || result.WalletBalance < 0 || result.PurchasedAt.IsZero() || result.DefinitionVersion == 0 {
		return v1.MiningRigResult{}, false, ErrInvalidResponse
	}
	switch action {
	case "status":
		if result.Cost != 0 || result.Units != 0 {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	case "build":
		if result.Cost <= 0 || result.Units != 0 {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	case "power":
		if result.Cost <= 0 || !result.PowerPaid || result.ProductionReadyAt.IsZero() {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	case "collect":
		if result.Cost != 0 || result.Units <= 0 || result.PowerPaid || result.LastMinedAt.IsZero() {
			return v1.MiningRigResult{}, false, ErrInvalidResponse
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

// Prestige atomically applies one guild-scoped XP reset through NekoDB.
func (db *Database) Prestige(ctx context.Context, guildID, userID, requestID, idempotencyKey string) (v1.PrestigeResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		idempotencyKey == "" || len(idempotencyKey) > 128 {
		return v1.PrestigeResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "prestige",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, PrestigeAction: "claim", IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.PrestigeResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "prestige" ||
		response.CommandResult.Kind != "economy.prestige.v1" || response.CommandResult.Prestige == nil {
		return v1.PrestigeResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Prestige
	if result.GuildID != guildID || result.UserID != userID || result.PreviousExperience <= 0 ||
		result.PreviousLevel < 2 || result.Prestige == 0 || result.ClaimedAt.IsZero() || result.DefinitionVersion == 0 {
		return v1.PrestigeResult{}, false, ErrInvalidResponse
	}
	return *result, response.CommandResult.Duplicate, nil
}

// Achievement reads configured milestones or atomically claims a one-time
// NekoCoin reward. Retried claims must reuse the same request and idempotency IDs.
func (db *Database) Achievement(ctx context.Context, guildID, userID, action, achievementID, requestID, idempotencyKey string) (v1.AchievementsResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		(action != "list" && action != "claim") || (action == "list" && (achievementID != "" || idempotencyKey != "")) ||
		(action == "claim" && (!validNekoAssetID(achievementID) || idempotencyKey == "" || len(idempotencyKey) > 128)) {
		return v1.AchievementsResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "achievements",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, AchievementAction: action,
		AchievementID: achievementID, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) {
			switch remote.Code {
			case "ACHIEVEMENT_LOCKED":
				return v1.AchievementsResult{}, false, ErrAchievementLocked
			case "ACHIEVEMENT_CLAIMED":
				return v1.AchievementsResult{}, false, ErrAchievementClaimed
			}
		}
		return v1.AchievementsResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "achievements" ||
		response.CommandResult.Kind != "economy.achievements.v1" || response.CommandResult.Achievements == nil {
		return v1.AchievementsResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.Achievements
	if result.Action != action || result.GuildID != guildID || result.UserID != userID || result.DefinitionVersion == 0 ||
		len(result.Items) > 16 || action == "claim" && (result.AchievementID != achievementID || result.RewardNekoCoins <= 0 || result.Balance < 0 || len(result.Items) != 0 || result.ClaimedAt.IsZero()) ||
		action == "list" && (result.AchievementID != "" || result.RewardNekoCoins != 0 || len(result.Items) == 0 || result.Balance < 0) {
		return v1.AchievementsResult{}, false, ErrInvalidResponse
	}
	for index, item := range result.Items {
		if !validNekoAssetID(item.ID) || !validCatalogLabel(item.Name) || item.RewardNekoCoins <= 0 ||
			(index > 0 && result.Items[index-1].ID >= item.ID) {
			return v1.AchievementsResult{}, false, ErrInvalidResponse
		}
	}
	return *result, response.CommandResult.Duplicate, nil
}

func validNekoAssetID(id string) bool {
	if len(id) == 0 || len(id) > 32 || id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validBountyID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func validBountyDescription(description string) bool {
	text := strings.TrimSpace(description)
	if text != description || len([]rune(text)) < 8 || len([]rune(text)) > 240 || !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return false
		}
	}
	return true
}

func validBountySummary(item v1.BountyResult, guildID string) bool {
	return item.GuildID == guildID && validBountyID(item.BountyID) && validDiscordID(item.CreatorID) &&
		validBountyDescription(item.Description) && item.Reward > 0 && item.UpdatedAt.IsZero() == false &&
		(item.State == "open" || item.State == "claimed" || item.State == "approved" || item.State == "cancelled") &&
		(item.ClaimantID == "" || validDiscordID(item.ClaimantID))
}

// Reward claims one registered non-daily cooldown reward from NekoDB.
func (db *Database) Reward(ctx context.Context, kind, guildID, userID, idempotencyKey string) (int64, int64, bool, error) {
	if kind != "weekly" && kind != "work" {
		return 0, 0, false, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, kind, guildID, userID, "", 0, idempotencyKey)
	if err != nil {
		return 0, 0, false, err
	}
	if result.Reward == nil || result.Reward.Kind != kind {
		return 0, 0, false, ErrInvalidResponse
	}
	return result.Reward.Amount, result.Reward.Balance, result.Duplicate, nil
}

// GatheringReward claims one configured fishing, mining, or crime outcome. The durable
// NekoDB receipt supplies the same outcome when a Discord request is replayed.
func (db *Database) GatheringReward(ctx context.Context, kind, guildID, userID, idempotencyKey string) (string, int64, int64, bool, error) {
	if (kind != "fishing" && kind != "mining" && kind != "crime") || !validDiscordID(guildID) || !validDiscordID(userID) || idempotencyKey == "" {
		return "", 0, 0, false, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, kind, guildID, userID, "", 0, idempotencyKey)
	if err != nil {
		return "", 0, 0, false, err
	}
	if result.Reward == nil || result.Reward.Kind != kind || !validCatalogID(result.Reward.OutcomeID) ||
		!validCatalogLabel(result.Reward.OutcomeName) || result.Reward.Amount <= 0 || result.Reward.Balance < result.Reward.Amount ||
		result.Reward.DefinitionVersion == 0 || result.Reward.ClaimedAt.IsZero() {
		return "", 0, 0, false, ErrInvalidResponse
	}
	return result.Reward.OutcomeName, result.Reward.Amount, result.Reward.Balance, result.Duplicate, nil
}

// Slots performs one guild-scoped wager through NekoDB. The idempotency key
// must remain stable when resolving an unknown transport outcome.
func (db *Database) Slots(ctx context.Context, guildID, userID string, bet int64, idempotencyKey string) (v1.SlotsResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || bet < 1 || bet > 1_000_000_000 ||
		idempotencyKey == "" {
		return v1.SlotsResult{}, false, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, "slots", guildID, userID, "", bet, idempotencyKey)
	if err != nil {
		return v1.SlotsResult{}, false, err
	}
	spin := result.Slots
	if result.Kind != "economy.slots.v1" || spin == nil || spin.GuildID != guildID || spin.UserID != userID ||
		spin.Bet != bet || spin.Payout < 0 || spin.Payout > bet*10 ||
		spin.Net != spin.Payout-bet || spin.Balance < 0 || spin.PlayedAt.IsZero() || spin.DefinitionVersion == 0 ||
		result.DefinitionVersion != spin.DefinitionVersion || spin.Symbols[0] == "" || spin.Symbols[1] == "" || spin.Symbols[2] == "" {
		return v1.SlotsResult{}, false, ErrInvalidResponse
	}
	return *spin, result.Duplicate, nil
}

// Coinflip performs one guild-scoped Neko Coins wager through NekoDB. Keep
// idempotencyKey stable when resolving an unknown transport outcome.
func (db *Database) Coinflip(ctx context.Context, guildID, userID, choice string, bet int64,
	idempotencyKey string) (v1.CoinflipResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || (choice != "heads" && choice != "tails") ||
		bet < 1 || bet > 1_000_000_000 || idempotencyKey == "" {
		return v1.CoinflipResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "coinflip", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ItemID: choice, Amount: bet, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "COOLDOWN" {
			return v1.CoinflipResult{}, false, ErrRewardCooldown
		}
		return v1.CoinflipResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "coinflip" ||
		response.CommandResult.Kind != "economy.coinflip.v1" || response.CommandResult.Coinflip == nil {
		return v1.CoinflipResult{}, false, ErrInvalidResponse
	}
	flip := response.CommandResult.Coinflip
	if flip.GuildID != guildID || flip.UserID != userID || flip.Choice != choice ||
		(flip.Outcome != "heads" && flip.Outcome != "tails") || flip.Won != (flip.Outcome == flip.Choice) ||
		flip.Bet != bet || flip.Payout < 0 || flip.Payout > 2*bet || flip.Payout != map[bool]int64{true: 2 * bet, false: 0}[flip.Won] ||
		flip.Net != flip.Payout-bet || flip.Balance < 0 || flip.PlayedAt.IsZero() || flip.DefinitionVersion == 0 ||
		response.CommandResult.DefinitionVersion != flip.DefinitionVersion {
		return v1.CoinflipResult{}, false, ErrInvalidResponse
	}
	return *flip, response.CommandResult.Duplicate, nil
}

// RockPaperScissors performs one guild-scoped Neko Coins wager through NekoDB.
// Keep idempotencyKey stable when resolving an unknown transport outcome.
func (db *Database) RockPaperScissors(ctx context.Context, guildID, userID, choice string, bet int64,
	idempotencyKey string) (v1.RockPaperScissorsResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) ||
		(choice != "rock" && choice != "paper" && choice != "scissors") || bet < 1 || bet > 1_000_000_000 || idempotencyKey == "" {
		return v1.RockPaperScissorsResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "rockpaperscissors", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ItemID: choice, Amount: bet, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "COOLDOWN" {
			return v1.RockPaperScissorsResult{}, false, ErrRewardCooldown
		}
		return v1.RockPaperScissorsResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "rockpaperscissors" ||
		response.CommandResult.Kind != "economy.rockpaperscissors.v1" || response.CommandResult.RockPaperScissors == nil {
		return v1.RockPaperScissorsResult{}, false, ErrInvalidResponse
	}
	result := response.CommandResult.RockPaperScissors
	if result.GuildID != guildID || result.UserID != userID || result.Choice != choice ||
		(result.Outcome != "rock" && result.Outcome != "paper" && result.Outcome != "scissors") ||
		result.Tie != (result.Choice == result.Outcome) ||
		result.Won != (!result.Tie && ((choice == "rock" && result.Outcome == "scissors") ||
			(choice == "paper" && result.Outcome == "rock") || (choice == "scissors" && result.Outcome == "paper"))) ||
		result.Bet != bet || result.Payout < 0 || result.Payout > 2*bet ||
		result.Payout != map[bool]int64{true: 2 * bet, false: map[bool]int64{true: bet, false: 0}[result.Tie]}[result.Won] ||
		result.Net != result.Payout-bet || result.Balance < 0 || result.PlayedAt.IsZero() || result.DefinitionVersion == 0 ||
		response.CommandResult.DefinitionVersion != result.DefinitionVersion {
		return v1.RockPaperScissorsResult{}, false, ErrInvalidResponse
	}
	return *result, response.CommandResult.Duplicate, nil
}

// OpenCrates consumes configured inventory crates and returns their durable,
// weighted item rewards. The stable request key makes retries safe after an
// uncertain transport result.
func (db *Database) OpenCrates(ctx context.Context, guildID, userID string, amount int64,
	idempotencyKey string) (v1.CrateOpenResult, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || amount < 1 || amount > 10 || idempotencyKey == "" {
		return v1.CrateOpenResult{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "opencrates", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, Quantity: amount, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "COOLDOWN" {
			return v1.CrateOpenResult{}, false, ErrRewardCooldown
		}
		return v1.CrateOpenResult{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "opencrates" ||
		response.CommandResult.Kind != "economy.opencrates.v1" || response.CommandResult.CrateOpen == nil {
		return v1.CrateOpenResult{}, false, ErrInvalidResponse
	}
	opened := response.CommandResult.CrateOpen
	if opened.GuildID != guildID || opened.UserID != userID || !validCatalogID(opened.CrateID) ||
		!validCatalogLabel(opened.CrateName) || opened.Opened != amount || opened.OpenedAt.IsZero() ||
		opened.DefinitionVersion == 0 || response.CommandResult.DefinitionVersion != opened.DefinitionVersion ||
		len(opened.Rewards) == 0 || len(opened.Rewards) > 32 {
		return v1.CrateOpenResult{}, false, ErrInvalidResponse
	}
	for _, reward := range opened.Rewards {
		if !validCatalogID(reward.ID) || !validCatalogLabel(reward.Name) || reward.Count < 1 || reward.Count > amount*10_000 {
			return v1.CrateOpenResult{}, false, ErrInvalidResponse
		}
	}
	return *opened, response.CommandResult.Duplicate, nil
}

// RecordModerationCase stores an outcome already authorized and performed by
// Neko-Tori. It does not issue Discord moderation requests. The supplied key
// must remain stable when resolving an unknown transport outcome.
func (db *Database) RecordModerationCase(ctx context.Context, guildID, actorID, targetID, action, reason string,
	duration time.Duration, idempotencyKey string) (v1.ModerationCase, bool, error) {
	if duration < 0 || duration%time.Millisecond != 0 || duration > 28*24*time.Hour || idempotencyKey == "" || len(reason) > 512 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "moderation-case", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, TargetID: targetID, ModerationAction: action,
		Reason: reason, DurationMS: duration.Milliseconds(), IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.ModerationCase{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "moderation-case" || response.CommandResult.ModerationCase == nil {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	caseRecord := *response.CommandResult.ModerationCase
	if caseRecord.Number == 0 || caseRecord.GuildID != guildID || caseRecord.ActorID != actorID ||
		caseRecord.TargetID != targetID || caseRecord.Action != action || caseRecord.Duration != duration.Milliseconds() ||
		len(caseRecord.Reason) > 512 || caseRecord.Status != v1.ModerationCaseStatusSucceeded || caseRecord.CompletedAt.IsZero() {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	return caseRecord, response.CommandResult.Duplicate, nil
}

// BeginModerationCase writes a durable pending intent before a Discord action.
// A duplicate response must never be treated as permission to repeat the action.
func (db *Database) BeginModerationCase(ctx context.Context, guildID, actorID, targetID, action, reason string,
	duration time.Duration, idempotencyKey string) (v1.ModerationCase, bool, error) {
	if duration < 0 || duration%time.Millisecond != 0 || duration > 28*24*time.Hour ||
		idempotencyKey == "" || len(reason) > 512 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "moderation-case", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, TargetID: targetID, ModerationAction: action, ModerationPhase: "begin",
		Reason: reason, DurationMS: duration.Milliseconds(), IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.ModerationCase{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "moderation-case" || response.CommandResult.ModerationCase == nil {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	caseRecord := *response.CommandResult.ModerationCase
	if caseRecord.Number == 0 || caseRecord.GuildID != guildID || caseRecord.ActorID != actorID ||
		caseRecord.TargetID != targetID || caseRecord.Action != action || caseRecord.Duration != duration.Milliseconds() ||
		len(caseRecord.Reason) > 512 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	if caseRecord.Status == v1.ModerationCaseStatusPending {
		if !caseRecord.CompletedAt.IsZero() {
			return v1.ModerationCase{}, false, ErrInvalidResponse
		}
	} else if !response.CommandResult.Duplicate ||
		(caseRecord.Status != v1.ModerationCaseStatusSucceeded && caseRecord.Status != v1.ModerationCaseStatusFailed &&
			caseRecord.Status != v1.ModerationCaseStatusUnknown) || caseRecord.CompletedAt.IsZero() {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	return caseRecord, response.CommandResult.Duplicate, nil
}

// BeginModerationPurgeCase stores a channel-scoped purge intent before Discord
// performs the bounded message deletion.
func (db *Database) BeginModerationPurgeCase(ctx context.Context, guildID, actorID, channelID, reason string,
	limit int, idempotencyKey string) (v1.ModerationCase, bool, error) {
	if ctx == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || !validDiscordID(channelID) ||
		limit < 1 || limit > 100 || idempotencyKey == "" || len(reason) > 512 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "moderation-case", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, TargetID: channelID, ModerationAction: "purge", ModerationPhase: "begin",
		Reason: reason, PurgeLimit: limit, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.ModerationCase{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "moderation-case" || response.CommandResult.ModerationCase == nil {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	caseRecord := *response.CommandResult.ModerationCase
	if caseRecord.Number == 0 || caseRecord.GuildID != guildID || caseRecord.ActorID != actorID || caseRecord.TargetID != channelID ||
		caseRecord.Action != "purge" || caseRecord.PurgeLimit != limit || caseRecord.Duration != 0 || len(caseRecord.Reason) > 512 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	if caseRecord.Status == v1.ModerationCaseStatusPending {
		if !caseRecord.CompletedAt.IsZero() {
			return v1.ModerationCase{}, false, ErrInvalidResponse
		}
	} else if !response.CommandResult.Duplicate ||
		(caseRecord.Status != v1.ModerationCaseStatusSucceeded && caseRecord.Status != v1.ModerationCaseStatusFailed &&
			caseRecord.Status != v1.ModerationCaseStatusUnknown) || caseRecord.CompletedAt.IsZero() {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	return caseRecord, response.CommandResult.Duplicate, nil
}

// CompleteModerationCase records a final outcome for a previously reserved case.
// Unknown outcomes remain terminal until a separate reconciliation workflow exists.
func (db *Database) CompleteModerationCase(ctx context.Context, guildID, actorID, idempotencyKey, outcome string) (v1.ModerationCase, bool, error) {
	status := v1.ModerationCaseStatus(outcome)
	if idempotencyKey == "" || actorID == "" ||
		(status != v1.ModerationCaseStatusSucceeded && status != v1.ModerationCaseStatusFailed && status != v1.ModerationCaseStatusUnknown) {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "moderation-case", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModerationPhase: "complete", ModerationOutcome: outcome, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.ModerationCase{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "moderation-case" || response.CommandResult.ModerationCase == nil {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	caseRecord := *response.CommandResult.ModerationCase
	if caseRecord.Number == 0 || caseRecord.GuildID != guildID || caseRecord.ActorID != actorID ||
		caseRecord.TargetID == "" || caseRecord.Action == "" || caseRecord.Status != status || caseRecord.CompletedAt.IsZero() {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	return caseRecord, response.CommandResult.Duplicate, nil
}

// ResolveModerationCase appends a moderator's evidence-backed review to one
// pending or unknown case. It never repeats the Discord action and preserves
// the original case status.
func (db *Database) ResolveModerationCase(ctx context.Context, guildID, actorID string, caseNumber uint64,
	outcome, note, idempotencyKey string) (v1.ModerationCase, bool, error) {
	if ctx == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || caseNumber == 0 ||
		(outcome != "succeeded" && outcome != "failed") || !utf8.ValidString(note) || len(note) == 0 || len(note) > 512 ||
		strings.TrimSpace(note) != note || idempotencyKey == "" || len(idempotencyKey) > 128 {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "moderation-case", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModerationPhase: "reconcile", ModerationOutcome: outcome,
		ModerationCaseNumber: caseNumber, Reason: note, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.ModerationCase{}, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "moderation-case" || response.CommandResult.ModerationCase == nil {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	caseRecord := *response.CommandResult.ModerationCase
	if caseRecord.Number != caseNumber || caseRecord.GuildID != guildID ||
		(caseRecord.Status != v1.ModerationCaseStatusPending && caseRecord.Status != v1.ModerationCaseStatusUnknown) ||
		caseRecord.ResolutionOutcome != outcome || caseRecord.ResolvedBy != actorID || caseRecord.ResolutionNote != note ||
		caseRecord.ResolvedAt.IsZero() ||
		caseRecord.Status == v1.ModerationCaseStatusPending && !caseRecord.CompletedAt.IsZero() ||
		caseRecord.Status == v1.ModerationCaseStatusUnknown && caseRecord.CompletedAt.IsZero() {
		return v1.ModerationCase{}, false, ErrInvalidResponse
	}
	return caseRecord, response.CommandResult.Duplicate, nil
}

// ModerationHistory reads a bounded newest-first case list for one guild.
// NekoDB enforces the separate moderation-history operation grant.
func (db *Database) ModerationHistory(ctx context.Context, guildID string, limit int) ([]v1.ModerationCase, error) {
	if ctx == nil || !validDiscordID(guildID) || limit < 1 || limit > 20 {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-history", Namespace: db.namespace,
		GuildID: guildID, Limit: limit})
	if err != nil {
		return nil, err
	}
	if len(response.ModerationCases) > limit {
		return nil, ErrInvalidResponse
	}
	for i, item := range response.ModerationCases {
		if item.GuildID != guildID || item.Number == 0 || !validDiscordID(item.ActorID) ||
			!validDiscordID(item.TargetID) || len(item.Reason) > 512 || item.CreatedAt.IsZero() ||
			(i > 0 && response.ModerationCases[i-1].Number <= item.Number) {
			return nil, ErrInvalidResponse
		}
		switch item.Action {
		case "warn", "timeout", "timeout_clear", "kick", "ban", "unban":
			if item.PurgeLimit != 0 {
				return nil, ErrInvalidResponse
			}
		case "purge":
			if item.PurgeLimit < 1 {
				return nil, ErrInvalidResponse
			}
		default:
			return nil, ErrInvalidResponse
		}
		switch item.Status {
		case v1.ModerationCaseStatusPending:
			if !item.CompletedAt.IsZero() {
				return nil, ErrInvalidResponse
			}
		case v1.ModerationCaseStatusSucceeded, v1.ModerationCaseStatusFailed, v1.ModerationCaseStatusUnknown:
			if item.CompletedAt.IsZero() {
				return nil, ErrInvalidResponse
			}
		default:
			return nil, ErrInvalidResponse
		}
		if item.ResolutionOutcome == "" {
			if item.ResolvedBy != "" || item.ResolutionNote != "" || !item.ResolvedAt.IsZero() {
				return nil, ErrInvalidResponse
			}
		} else if (item.Status != v1.ModerationCaseStatusPending && item.Status != v1.ModerationCaseStatusUnknown) ||
			(item.ResolutionOutcome != "succeeded" && item.ResolutionOutcome != "failed") ||
			!validDiscordID(item.ResolvedBy) || !utf8.ValidString(item.ResolutionNote) || len(item.ResolutionNote) == 0 ||
			len(item.ResolutionNote) > 512 || strings.TrimSpace(item.ResolutionNote) != item.ResolutionNote ||
			item.ResolvedAt.IsZero() || item.Status == v1.ModerationCaseStatusPending && !item.CompletedAt.IsZero() ||
			item.Status == v1.ModerationCaseStatusUnknown && item.CompletedAt.IsZero() {
			return nil, ErrInvalidResponse
		}
	}
	return response.ModerationCases, nil
}

// ModerationCase reads one exact case inside a guild. The server requires the
// separately granted moderation-history operation for this request.
func (db *Database) ModerationCase(ctx context.Context, guildID string, number uint64) (v1.ModerationCase, error) {
	if ctx == nil || !validDiscordID(guildID) || number == 0 {
		return v1.ModerationCase{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "moderation-history", Namespace: db.namespace,
		GuildID: guildID, ModerationCaseNumber: number})
	if err != nil {
		return v1.ModerationCase{}, err
	}
	if len(response.ModerationCases) != 1 {
		return v1.ModerationCase{}, ErrInvalidResponse
	}
	item := response.ModerationCases[0]
	if item.GuildID != guildID || item.Number != number || !validModerationCase(item) {
		return v1.ModerationCase{}, ErrInvalidResponse
	}
	return item, nil
}

func validModerationCase(item v1.ModerationCase) bool {
	if item.Number == 0 || !validDiscordID(item.GuildID) || !validDiscordID(item.ActorID) ||
		!validDiscordID(item.TargetID) || len(item.Reason) > 512 || item.CreatedAt.IsZero() {
		return false
	}
	switch item.Action {
	case "warn", "timeout", "timeout_clear", "kick", "ban", "unban":
		if item.PurgeLimit != 0 {
			return false
		}
	case "purge":
		if item.PurgeLimit < 1 || item.PurgeLimit > 100 {
			return false
		}
	default:
		return false
	}
	switch item.Status {
	case v1.ModerationCaseStatusPending:
		if !item.CompletedAt.IsZero() {
			return false
		}
	case v1.ModerationCaseStatusSucceeded, v1.ModerationCaseStatusFailed, v1.ModerationCaseStatusUnknown:
		if item.CompletedAt.IsZero() {
			return false
		}
	default:
		return false
	}
	if item.ResolutionOutcome == "" {
		return item.ResolvedBy == "" && item.ResolutionNote == "" && item.ResolvedAt.IsZero()
	}
	return (item.Status == v1.ModerationCaseStatusPending || item.Status == v1.ModerationCaseStatusUnknown) &&
		(item.ResolutionOutcome == "succeeded" || item.ResolutionOutcome == "failed") &&
		validDiscordID(item.ResolvedBy) && utf8.ValidString(item.ResolutionNote) &&
		len(item.ResolutionNote) > 0 && len(item.ResolutionNote) <= 512 &&
		strings.TrimSpace(item.ResolutionNote) == item.ResolutionNote && !item.ResolvedAt.IsZero()
}

func validDiscordID(value string) bool {
	if len(value) == 0 || len(value) > 20 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// Purchase charges the user's guild wallet and adds the item through one
// versioned NekoDB command transaction. The caller must preserve the key when
// resolving an unknown transport outcome.
func (db *Database) Purchase(ctx context.Context, guildID, userID, itemID, idempotencyKey string) (string, int64, int64, int64, bool, error) {
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "buy", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, ItemID: itemID, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "INSUFFICIENT_FUNDS" {
			return "", 0, 0, 0, false, ErrInsufficientFunds
		}
		if errors.As(err, &remote) && remote.Code == "ITEM_SOLD_OUT" {
			return "", 0, 0, 0, false, ErrItemSoldOut
		}
		return "", 0, 0, 0, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "buy" || response.CommandResult.Purchase == nil {
		return "", 0, 0, 0, false, ErrInvalidResponse
	}
	purchase := response.CommandResult.Purchase
	if purchase.GuildID != guildID || purchase.UserID != userID || purchase.ItemID != itemID || !validCatalogLabel(purchase.Name) ||
		purchase.Price <= 0 || purchase.Balance < 0 || purchase.Quantity <= 0 || !validStock(purchase.StockLimit, purchase.RemainingStock) {
		return "", 0, 0, 0, false, ErrInvalidResponse
	}
	return purchase.Name, purchase.Price, purchase.Balance, purchase.Quantity, response.CommandResult.Duplicate, nil
}

// Marketplace submits one guild-scoped offer operation to NekoDB. Mutation
// calls use the Discord invocation ID as a durable idempotency key and are
// never retried automatically by this adapter.
func (db *Database) Marketplace(ctx context.Context, guildID, userID, action, cursor, itemID, listingID string,
	quantity, unitPrice int64, requestID, idempotencyKey string) (v1.CommandResult, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	switch action {
	case "browse":
		if cursor != "" && !marketplaceCursorPattern.MatchString(cursor) || itemID != "" || listingID != "" || quantity != 0 || unitPrice != 0 || idempotencyKey != "" {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "list":
		if cursor != "" || !validCatalogID(itemID) || listingID != "" || quantity < 1 || quantity > 10_000 ||
			unitPrice < 1 || idempotencyKey == "" || len(idempotencyKey) > 64 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "buy":
		if cursor != "" || itemID != "" || !marketplaceListingIDPattern.MatchString(listingID) || quantity < 1 || quantity > 10_000 ||
			unitPrice != 0 || idempotencyKey == "" || len(idempotencyKey) > 64 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "cancel":
		if cursor != "" || itemID != "" || !marketplaceListingIDPattern.MatchString(listingID) || quantity != 0 || unitPrice != 0 ||
			idempotencyKey == "" || len(idempotencyKey) > 64 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	default:
		return v1.CommandResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "market",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, MarketplaceAction: action,
		MarketplaceCursor: cursor, ItemID: itemID, ListingID: listingID, Quantity: quantity, Amount: unitPrice,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.CommandResult{}, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "market" || result.Kind != "economy.marketplace.v1" {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	switch action {
	case "browse":
		if result.MarketListings == nil || len(result.MarketListings) > 25 || result.MarketListing != nil || result.MarketPurchase != nil ||
			result.MarketMore != (result.MarketCursor != "") || result.MarketCursor != "" && !marketplaceCursorPattern.MatchString(result.MarketCursor) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
		seen := make(map[string]struct{}, len(result.MarketListings))
		for _, listing := range result.MarketListings {
			if !validMarketplaceListing(listing, guildID) {
				return v1.CommandResult{}, ErrInvalidResponse
			}
			if _, ok := seen[listing.ID]; ok {
				return v1.CommandResult{}, ErrInvalidResponse
			}
			seen[listing.ID] = struct{}{}
		}
	case "list", "cancel":
		if result.MarketListing == nil || result.MarketPurchase != nil || len(result.MarketListings) != 0 ||
			!validMarketplaceListing(result.MarketListing.Listing, guildID) || result.MarketListing.Cancelled != (action == "cancel") {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "buy":
		purchase := result.MarketPurchase
		if purchase == nil || result.MarketListing != nil || len(result.MarketListings) != 0 || purchase.GuildID != guildID ||
			purchase.BuyerID != userID || !validDiscordID(purchase.SellerID) || purchase.ListingID != listingID ||
			!validCatalogID(purchase.ItemID) || !validCatalogLabel(purchase.Name) || purchase.Quantity != quantity ||
			purchase.UnitPrice <= 0 || purchase.Quantity > math.MaxInt64/purchase.UnitPrice ||
			purchase.Total != purchase.UnitPrice*purchase.Quantity || purchase.BuyerBalance < 0 || purchase.SellerBalance < 0 || purchase.PurchasedAt.IsZero() {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	return *result, nil
}

// StockMarket delegates guild-scoped virtual quotes and trades to NekoDB.
// It never retries a write when the remote commit result is unknown.
func (db *Database) StockMarket(ctx context.Context, guildID, userID, action, assetID string, shares int64,
	requestID, idempotencyKey string) (v1.CommandResult, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 ||
		idempotencyKey == "" || len(idempotencyKey) > 64 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	switch action {
	case "quote", "portfolio", "dividend":
		if assetID != "" || shares != 0 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "buy", "sell":
		if !stockAssetIDPattern.MatchString(assetID) || shares < 1 || shares > 1_000_000_000 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	default:
		return v1.CommandResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "stocks",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, StockAction: action, ItemID: assetID,
		Quantity: shares, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.CommandResult{}, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "stocks" || result.Kind != "economy.stockmarket.v1" || result.StockMarket == nil {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	market := result.StockMarket
	if market.Action != action || market.GuildID != guildID || market.UserID != userID || market.TransactedAt.IsZero() ||
		market.DefinitionVersion == 0 || len(market.Quotes) > 16 || len(market.Portfolio) > 16 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	for index, quote := range market.Quotes {
		if !stockAssetIDPattern.MatchString(quote.AssetID) || !validCatalogLabel(quote.Name) || quote.Price < 1 ||
			quote.GuildID != guildID || quote.AsOf.IsZero() || (index > 0 && market.Quotes[index-1].AssetID >= quote.AssetID) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	for index, position := range market.Portfolio {
		if !stockAssetIDPattern.MatchString(position.AssetID) || !validCatalogLabel(position.Name) ||
			position.Shares < 1 || position.Shares > 1_000_000_000 ||
			(index > 0 && market.Portfolio[index-1].AssetID >= position.AssetID) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	if action == "dividend" {
		if market.Dividend <= 0 || market.Balance < 0 || !validDate(market.DividendDay) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	} else if market.Dividend != 0 || market.DividendDay != "" {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	if action == "buy" || action == "sell" {
		if market.AssetID != assetID || market.Shares != shares || market.UnitPrice < 1 || market.Total < 1 ||
			market.Balance < 0 || market.Position < 0 || market.Position > 1_000_000_000 ||
			shares > math.MaxInt64/market.UnitPrice || market.Total != shares*market.UnitPrice {
			return v1.CommandResult{}, ErrInvalidResponse
		}
		foundQuote := false
		for _, quote := range market.Quotes {
			if quote.AssetID == assetID && quote.Price == market.UnitPrice {
				foundQuote = true
				break
			}
		}
		if !foundQuote {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	} else if market.AssetID != "" || market.Shares != 0 || market.UnitPrice != 0 || market.Total != 0 || market.Position != 0 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	return *result, nil
}

// CryptoMarket delegates guild-scoped virtual-token reads and trades to NekoDB.
// Read operations carry no receipt key; buy and sell are durably idempotent.
func (db *Database) CryptoMarket(ctx context.Context, guildID, userID, action, assetID string, units int64,
	requestID, idempotencyKey string) (v1.CommandResult, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || requestID == "" || len(requestID) > 128 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	mutating := action == "buy" || action == "sell"
	if mutating && (idempotencyKey == "" || len(idempotencyKey) > 64) || !mutating && idempotencyKey != "" {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	switch action {
	case "market", "wallet":
		if assetID != "" || units != 0 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	case "buy", "sell":
		if !stockAssetIDPattern.MatchString(assetID) || units < 1 || units > 1_000_000_000 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	default:
		return v1.CommandResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "crypto",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, CryptoAction: action, ItemID: assetID,
		Quantity: units, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.CommandResult{}, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "crypto" || result.Kind != "economy.crypto.v1" || result.CryptoMarket == nil {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	market := result.CryptoMarket
	if market.Action != action || market.GuildID != guildID || market.UserID != userID || market.TransactedAt.IsZero() ||
		market.DefinitionVersion == 0 || len(market.Quotes) > 16 || len(market.Holdings) > 16 {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	for index, quote := range market.Quotes {
		if !stockAssetIDPattern.MatchString(quote.AssetID) || !validCatalogLabel(quote.Name) || quote.PriceNekoCoins < 1 ||
			(index > 0 && market.Quotes[index-1].AssetID >= quote.AssetID) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	for index, holding := range market.Holdings {
		if !stockAssetIDPattern.MatchString(holding.AssetID) || !validCatalogLabel(holding.Name) || holding.Units < 1 ||
			holding.Units > 1_000_000_000 || (index > 0 && market.Holdings[index-1].AssetID >= holding.AssetID) {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	if action == "market" {
		if market.NekoCoinBalance != 0 || market.Holding != 0 || len(market.Holdings) != 0 || len(market.Quotes) == 0 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	} else if action == "wallet" {
		if market.NekoCoinBalance < 0 || len(market.Quotes) != 0 || market.AssetID != "" || market.Units != 0 ||
			market.UnitPrice != 0 || market.Total != 0 || market.Holding != 0 {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	} else {
		if market.AssetID != assetID || market.Units != units || market.UnitPrice < 1 || market.Total < 1 ||
			market.NekoCoinBalance < 0 || market.Holding < 0 || market.Holding > 1_000_000_000 ||
			units > math.MaxInt64/market.UnitPrice || market.Total != units*market.UnitPrice {
			return v1.CommandResult{}, ErrInvalidResponse
		}
	}
	return *result, nil
}

func validMarketplaceListing(listing v1.MarketListing, guildID string) bool {
	return marketplaceListingIDPattern.MatchString(listing.ID) && listing.GuildID == guildID && validDiscordID(listing.SellerID) &&
		validCatalogID(listing.ItemID) && validCatalogLabel(listing.Name) && listing.UnitPrice > 0 &&
		listing.Quantity > 0 && listing.Quantity <= 10_000 && !listing.CreatedAt.IsZero()
}

// Refund reverses a purchase owned by this same guild member. It uses a new
// stable idempotency key and never retries a write after an unknown outcome.
func (db *Database) Refund(ctx context.Context, guildID, userID, purchaseReference, idempotencyKey string) (string, int64, int64, bool, error) {
	if purchaseReference == "" || len(purchaseReference) > 64 || idempotencyKey == "" {
		return "", 0, 0, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "refund", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, PurchaseReference: purchaseReference, IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) {
			switch remote.Code {
			case "PURCHASE_NOT_FOUND":
				return "", 0, 0, false, ErrPurchaseNotFound
			case "ALREADY_REFUNDED":
				return "", 0, 0, false, ErrAlreadyRefunded
			case "ITEM_EQUIPPED":
				return "", 0, 0, false, ErrItemEquipped
			}
		}
		return "", 0, 0, false, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "refund" || response.CommandResult.Refund == nil {
		return "", 0, 0, false, ErrInvalidResponse
	}
	refund := response.CommandResult.Refund
	if refund.GuildID != guildID || refund.UserID != userID || refund.Reference != purchaseReference ||
		!validCatalogID(refund.ItemID) || !validCatalogLabel(refund.Name) || refund.Amount <= 0 ||
		refund.Balance < 0 || refund.Quantity < 0 || refund.RefundedAt.IsZero() {
		return "", 0, 0, false, ErrInvalidResponse
	}
	return refund.Name, refund.Amount, refund.Balance, response.CommandResult.Duplicate, nil
}

// Catalog reads the product list from the same NekoDB definition used to price
// purchases, preventing display prices from drifting from charged prices.
func (db *Database) Catalog(ctx context.Context, guildID, userID, requestID string) ([]catalog.Product, error) {
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "buy", Namespace: db.namespace,
		GuildID: guildID, UserID: userID})
	if err != nil {
		return nil, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "buy" ||
		len(response.CommandResult.Catalog) > 64 {
		return nil, ErrInvalidResponse
	}
	products := make([]catalog.Product, len(response.CommandResult.Catalog))
	for i, product := range response.CommandResult.Catalog {
		if !validCatalogID(product.ID) || !validCatalogLabel(product.Name) ||
			(product.CollectionID != "" && !validCatalogID(product.CollectionID)) || product.Price <= 0 ||
			!validStock(product.StockLimit, product.RemainingStock) ||
			!validCatalogNailMetadata(product.Category, product.NailDesign) ||
			!(catalog.Product{PreviewURL: product.PreviewURL}).ValidPreviewURL() ||
			(i > 0 && response.CommandResult.Catalog[i-1].ID >= product.ID) {
			return nil, ErrInvalidResponse
		}
		products[i] = catalog.Product{ID: product.ID, Name: product.Name, Price: product.Price,
			StockLimit: product.StockLimit, RemainingStock: product.RemainingStock, CollectionID: product.CollectionID,
			Category: product.Category, PreviewURL: product.PreviewURL}
		if product.NailDesign != nil {
			design := *product.NailDesign
			design.Colors = append([]string(nil), product.NailDesign.Colors...)
			products[i].NailDesign = &catalog.NailDesign{Colors: design.Colors, Shape: design.Shape, Length: design.Length,
				Design: design.Design, Finish: design.Finish, Rarity: design.Rarity, Season: design.Season}
		}
	}
	return products, nil
}

// HasActiveNailCollection reports whether the NekoDB-selected catalog for this
// guild contains a Nail Studio item in the active fashion collection. The
// catalog operation is read-only; a fresh correlation ID avoids reusing IDs
// across periodic presence checks.
func (db *Database) HasActiveNailCollection(ctx context.Context, guildID, userID, collectionID string) (bool, error) {
	if db == nil || db.client == nil || ctx == nil || !validDiscordID(guildID) || !validDiscordID(userID) ||
		!validCatalogID(collectionID) {
		return false, ErrInvalidResponse
	}
	requestID, err := newRequestID()
	if err != nil {
		return false, err
	}
	products, err := db.Catalog(ctx, guildID, userID, requestID)
	if err != nil {
		return false, err
	}
	for _, product := range products {
		if product.CollectionID == collectionID && product.Category == "nails" && product.NailDesign != nil {
			return true, nil
		}
	}
	return false, nil
}

// CurrentCollection reads the deterministic NekoDB fashion schedule for one guild.
func (db *Database) CurrentCollection(ctx context.Context, guildID, userID string) (catalog.ActiveCollection, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) {
		return catalog.ActiveCollection{}, ErrInvalidResponse
	}
	result, err := db.executeCommand(ctx, "collection", guildID, userID, "", 0, "")
	if err != nil {
		return catalog.ActiveCollection{}, err
	}
	active := result.ActiveCollection
	if result.Kind != "boutique.calendar.v1" || active == nil || active.GuildID != guildID ||
		!validCatalogID(active.CollectionID) || !validCatalogLabel(active.Name) || active.EvaluatedAt.IsZero() ||
		!validDate(active.LocalDate) || active.TimeZone == "" || active.TimeZone == "Local" {
		return catalog.ActiveCollection{}, ErrInvalidResponse
	}
	if _, err := time.LoadLocation(active.TimeZone); err != nil {
		return catalog.ActiveCollection{}, ErrInvalidResponse
	}
	if active.Season != "" && !oneOf(active.Season, "spring", "summer", "autumn", "winter") ||
		active.Segment != "" && !oneOf(active.Segment, "day", "evening", "night") ||
		active.EventID != "" && !validCatalogID(active.EventID) {
		return catalog.ActiveCollection{}, ErrInvalidResponse
	}
	return catalog.ActiveCollection{GuildID: active.GuildID, CollectionID: active.CollectionID, Name: active.Name,
		TimeZone: active.TimeZone, LocalDate: active.LocalDate, Season: active.Season, Segment: active.Segment,
		EventID: active.EventID, EvaluatedAt: active.EvaluatedAt}, nil
}

// SortedSetAdd inserts or updates a guild-scoped score. Reuse the idempotency
// key to resolve an uncertain commit; this adapter does not retry mutations.
func (db *Database) SortedSetAdd(ctx context.Context, guildID, setName, member string, score int64,
	idempotencyKey string) (changed bool, result WriteResult, err error) {
	if !validDiscordID(guildID) || !validSortedSetName(setName) || !validDiscordID(member) || idempotencyKey == "" {
		return false, WriteResult{}, ErrInvalidResponse
	}
	scoreValue := score
	response, err := db.do(ctx, v1.Request{Operation: "sorted-set-write", DataTypeAction: "add", GuildID: guildID,
		Namespace: db.namespace, Key: setName, Member: member, Score: &scoreValue, IdempotencyKey: idempotencyKey})
	if err != nil {
		return false, WriteResult{}, err
	}
	if response.SetChanged == nil || response.SetExists != nil || response.SetScore != nil || response.SortedSet != nil {
		return false, WriteResult{}, ErrInvalidResponse
	}
	result, err = writeResult(response)
	if err != nil {
		return false, WriteResult{}, err
	}
	return *response.SetChanged, result, nil
}

// SortedSetRemove deletes one member and returns its durable operation result.
func (db *Database) SortedSetRemove(ctx context.Context, guildID, setName, member, idempotencyKey string) (changed bool, result WriteResult, err error) {
	if !validDiscordID(guildID) || !validSortedSetName(setName) || !validDiscordID(member) || idempotencyKey == "" {
		return false, WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "sorted-set-write", DataTypeAction: "remove", GuildID: guildID,
		Namespace: db.namespace, Key: setName, Member: member, IdempotencyKey: idempotencyKey})
	if err != nil {
		return false, WriteResult{}, err
	}
	if response.SetChanged == nil || response.SetExists != nil || response.SetScore != nil || response.SortedSet != nil {
		return false, WriteResult{}, ErrInvalidResponse
	}
	result, err = writeResult(response)
	if err != nil {
		return false, WriteResult{}, err
	}
	return *response.SetChanged, result, nil
}

// SortedSetScore reads one member's score without exposing other guild data.
func (db *Database) SortedSetScore(ctx context.Context, guildID, setName, member string) (int64, bool, error) {
	if !validDiscordID(guildID) || !validSortedSetName(setName) || !validDiscordID(member) {
		return 0, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "sorted-set-read", DataTypeAction: "score", GuildID: guildID,
		Namespace: db.namespace, Key: setName, Member: member})
	if err != nil {
		return 0, false, err
	}
	if response.SetExists == nil || response.SetChanged != nil || response.Receipt != nil || response.SortedSet != nil ||
		(*response.SetExists && response.SetScore == nil) || (!*response.SetExists && response.SetScore != nil) {
		return 0, false, ErrInvalidResponse
	}
	if !*response.SetExists {
		return 0, false, nil
	}
	return *response.SetScore, true, nil
}

// SortedSetMembers returns the complete bounded sorted set in score order.
func (db *Database) SortedSetMembers(ctx context.Context, guildID, setName string) ([]SortedScore, error) {
	return db.sortedSetRead(ctx, guildID, setName, "members", nil, nil, 0)
}

// SortedSetRange returns scores in inclusive optional bounds, failing if the
// result would exceed limit rather than silently returning a partial page.
func (db *Database) SortedSetRange(ctx context.Context, guildID, setName string, min, max *int64, limit int) ([]SortedScore, error) {
	return db.sortedSetRead(ctx, guildID, setName, "range", min, max, limit)
}

func (db *Database) sortedSetRead(ctx context.Context, guildID, setName, action string, min, max *int64, limit int) ([]SortedScore, error) {
	if !validDiscordID(guildID) || !validSortedSetName(setName) || action == "range" && (limit < 1 || limit > 256) ||
		(action == "range" && min != nil && max != nil && *min > *max) {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "sorted-set-read", DataTypeAction: action, GuildID: guildID,
		Namespace: db.namespace, Key: setName, MinScore: min, MaxScore: max, Limit: limit})
	if err != nil {
		return nil, err
	}
	if response.SortedSet == nil || response.SetChanged != nil || response.SetExists != nil || response.SetScore != nil || response.Receipt != nil {
		return nil, ErrInvalidResponse
	}
	entries := *response.SortedSet
	maxEntries := 256
	if action == "range" {
		maxEntries = limit
	}
	if !validSortedScores(entries, maxEntries, min, max) {
		return nil, ErrInvalidResponse
	}
	result := make([]SortedScore, len(entries))
	for i, entry := range entries {
		result[i] = SortedScore{Member: entry.Member, Score: entry.Score}
	}
	return result, nil
}

// CounterAdd atomically applies a signed delta to one guild-scoped counter.
// The caller must reuse the idempotency key to resolve an uncertain result.
func (db *Database) CounterAdd(ctx context.Context, guildID, name string, delta int64,
	idempotencyKey string) (int64, WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || idempotencyKey == "" {
		return 0, WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "counter-write", Namespace: db.namespace,
		GuildID: guildID, Key: name, Amount: delta, IdempotencyKey: idempotencyKey})
	if err != nil {
		return 0, WriteResult{}, err
	}
	if response.Counter == nil || response.CounterExists == nil || !*response.CounterExists || response.Balance != nil ||
		response.Daily != nil || response.Transfer != nil || response.SetChanged != nil || response.SortedSet != nil {
		return 0, WriteResult{}, ErrInvalidResponse
	}
	result, err := writeResult(response)
	if err != nil {
		return 0, WriteResult{}, err
	}
	return *response.Counter, result, nil
}

// CounterGet reads a guild-scoped signed counter and distinguishes absent from zero.
func (db *Database) CounterGet(ctx context.Context, guildID, name string) (int64, bool, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) {
		return 0, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "counter-read", Namespace: db.namespace, GuildID: guildID, Key: name})
	if err != nil {
		return 0, false, err
	}
	if response.CounterExists == nil || (*response.CounterExists && response.Counter == nil) ||
		(!*response.CounterExists && response.Counter != nil) || response.Receipt != nil || response.Duplicate || response.SetChanged != nil || response.SortedSet != nil {
		return 0, false, ErrInvalidResponse
	}
	if !*response.CounterExists {
		return 0, false, nil
	}
	return *response.Counter, true, nil
}

// CountingGet binds the shared counting channel to the existing guild-scoped
// durable counter. The Discord message ID is the write idempotency key.
func (db *Database) CountingGet(ctx context.Context, guildID string) (int64, bool, error) {
	return db.CounterGet(ctx, guildID, "nekotori-counting-v1")
}

// CountingAdd records one message's counter transition using its Discord ID.
func (db *Database) CountingAdd(ctx context.Context, guildID, messageID string, delta int64) (int64, error) {
	value, _, err := db.CounterAdd(ctx, guildID, "nekotori-counting-v1", delta, messageID)
	return value, err
}

// WaterTreeCount records one guild's community tree-watering participation.
// A repeated Discord interaction ID returns the same count without incrementing.
func (db *Database) WaterTreeCount(ctx context.Context, guildID, interactionID string) (int64, bool, error) {
	value, result, err := db.CounterAdd(ctx, guildID, "nekotori-water-tree-v1", 1, interactionID)
	return value, result.Duplicate, err
}

// CountingCompareAndSwap atomically updates the shared counter only when the
// previously observed value and existence still match. The Discord message ID
// is the durable idempotency key across bot processes.
func (db *Database) CountingCompareAndSwap(ctx context.Context, guildID, messageID string,
	expected int64, expectedExists bool, next int64) (int64, error) {
	if !validDiscordID(guildID) || !validDiscordID(messageID) || (!expectedExists && expected != 0) {
		return 0, ErrInvalidResponse
	}
	request := v1.Request{Operation: "counter-write", Namespace: db.namespace, GuildID: guildID,
		Key: "nekotori-counting-v1", IdempotencyKey: messageID,
		ExpectedCounter: &expected, ExpectedCounterExists: &expectedExists, CounterValue: &next}
	response, err := db.do(ctx, request)
	if err != nil {
		return 0, err
	}
	if response.Counter == nil || response.CounterExists == nil || !*response.CounterExists || response.Receipt == nil ||
		response.Balance != nil || response.Daily != nil || response.Transfer != nil ||
		response.SetChanged != nil || response.SortedSet != nil {
		return 0, ErrInvalidResponse
	}
	if _, err := writeResult(response); err != nil {
		return 0, err
	}
	return *response.Counter, nil
}

func validSortedSetName(value string) bool {
	if len(value) == 0 || len(value) > 192 || !((value[0] >= 'A' && value[0] <= 'Z') ||
		(value[0] >= 'a' && value[0] <= 'z') || (value[0] >= '0' && value[0] <= '9')) {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("_.:/-", rune(c))) {
			return false
		}
	}
	return true
}

func validSortedScores(entries []v1.SortedSetEntry, limit int, min, max *int64) bool {
	if len(entries) > limit || len(entries) > 256 {
		return false
	}
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		if !validDiscordID(entry.Member) || min != nil && entry.Score < *min || max != nil && entry.Score > *max {
			return false
		}
		if _, exists := seen[entry.Member]; exists {
			return false
		}
		seen[entry.Member] = struct{}{}
		if i > 0 && (entries[i-1].Score > entry.Score || entries[i-1].Score == entry.Score && entries[i-1].Member >= entry.Member) {
			return false
		}
	}
	return true
}

func validDate(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func validCatalogNailMetadata(category string, design *v1.NailDesign) bool {
	product := catalog.Product{Category: category}
	if design == nil {
		return product.ValidNailMetadata()
	}
	product.NailDesign = &catalog.NailDesign{Colors: design.Colors, Shape: design.Shape, Length: design.Length,
		Design: design.Design, Finish: design.Finish, Rarity: design.Rarity, Season: design.Season}
	return product.ValidNailMetadata()
}

func validStock(limit, remaining int64) bool {
	if limit < 0 || limit > 1_000_000_000 || remaining < 0 || remaining > limit {
		return false
	}
	return limit != 0 || remaining == 0
}

// Inventory returns the sorted, guild-scoped inventory stored by NekoDB.
func (db *Database) Inventory(ctx context.Context, guildID, userID string) (map[string]int64, error) {
	result, err := db.executeCommand(ctx, "inventory", guildID, userID, "", 0, "")
	if err != nil {
		return nil, err
	}
	if result.Inventory == nil {
		return map[string]int64{}, nil
	}
	entries := make(map[string]int64, len(result.Inventory))
	for i, item := range result.Inventory {
		if !validCatalogID(item.ItemID) || item.Quantity <= 0 || (i > 0 && result.Inventory[i-1].ItemID >= item.ItemID) {
			return nil, ErrInvalidResponse
		}
		entries[item.ItemID] = item.Quantity
	}
	return entries, nil
}

// Wardrobe reads the current equipped cosmetic items for one guild member.
func (db *Database) Wardrobe(ctx context.Context, guildID, userID string) ([]catalog.WardrobeItem, error) {
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "wardrobe", Namespace: db.namespace,
		GuildID: guildID, UserID: userID})
	if err != nil {
		return nil, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "wardrobe" || result.Kind != "boutique.wardrobe.v1" ||
		result.WardrobeChange != nil || len(result.Wardrobe) > 16 {
		return nil, ErrInvalidResponse
	}
	items := make([]catalog.WardrobeItem, len(result.Wardrobe))
	for i, item := range result.Wardrobe {
		if !validWardrobeSlot(item.Slot) || !validCatalogID(item.ItemID) || !validCatalogLabel(item.Name) ||
			item.EquippedAt.IsZero() || (i > 0 && result.Wardrobe[i-1].Slot >= item.Slot) {
			return nil, ErrInvalidResponse
		}
		items[i] = catalog.WardrobeItem{Slot: item.Slot, ItemID: item.ItemID, Name: item.Name, EquippedAt: item.EquippedAt}
	}
	return items, nil
}

// SetWardrobeSlot equips an owned item or clears a slot, using the Discord
// request ID as its durable idempotency key. It never retries a mutation.
func (db *Database) SetWardrobeSlot(ctx context.Context, guildID, userID, slot, itemID, requestID string) (catalog.WardrobeItem, bool, error) {
	if !validWardrobeSlot(slot) || requestID == "" || len(requestID) > 128 || itemID != "" && !validCatalogID(itemID) {
		return catalog.WardrobeItem{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "wardrobe", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, Slot: slot, ItemID: itemID, IdempotencyKey: requestID})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) && remote.Code == "ITEM_NOT_OWNED" {
			return catalog.WardrobeItem{}, false, ErrItemNotOwned
		}
		return catalog.WardrobeItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "wardrobe" || result.Kind != "boutique.wardrobe.v1" || result.WardrobeChange == nil || result.Wardrobe != nil {
		return catalog.WardrobeItem{}, false, ErrInvalidResponse
	}
	item := result.WardrobeChange
	if item.GuildID != guildID || item.UserID != userID || item.Slot != slot || item.ItemID != itemID || item.EquippedAt.IsZero() ||
		(itemID != "" && (!validCatalogLabel(item.Name) || !validCatalogID(item.ItemID))) || (itemID == "" && item.Name != "") {
		return catalog.WardrobeItem{}, false, ErrInvalidResponse
	}
	return catalog.WardrobeItem{Slot: item.Slot, ItemID: item.ItemID, Name: item.Name, EquippedAt: item.EquippedAt}, result.Duplicate, nil
}

// WardrobePresets lists a member's named outfits within one guild.
func (db *Database) WardrobePresets(ctx context.Context, guildID, userID string) ([]catalog.WardrobePreset, error) {
	response, err := db.executeWardrobePreset(ctx, guildID, userID, "list", "", "")
	if err != nil {
		return nil, mapWardrobePresetError(err)
	}
	result := response.CommandResult
	if result == nil || result.WardrobePresets == nil || result.WardrobePreset != nil || len(result.WardrobePresets) > 10 {
		return nil, ErrInvalidResponse
	}
	presets := make([]catalog.WardrobePreset, len(result.WardrobePresets))
	for i, preset := range result.WardrobePresets {
		converted, ok := convertWardrobeItems(preset.Items)
		if !validPresetName(preset.Name) || preset.SavedAt.IsZero() || !ok || (i > 0 && result.WardrobePresets[i-1].Name >= preset.Name) {
			return nil, ErrInvalidResponse
		}
		presets[i] = catalog.WardrobePreset{Name: preset.Name, Items: converted, SavedAt: preset.SavedAt}
	}
	return presets, nil
}

// SaveWardrobePreset persists the current equipped look under a bounded name.
func (db *Database) SaveWardrobePreset(ctx context.Context, guildID, userID, name, requestID string) (bool, error) {
	if !validPresetName(name) || requestID == "" {
		return false, ErrInvalidResponse
	}
	response, err := db.executeWardrobePreset(ctx, guildID, userID, "save", name, requestID)
	if err != nil {
		return false, mapWardrobePresetError(err)
	}
	if !validWardrobePresetResult(response.CommandResult, guildID, userID, name, false) {
		return false, ErrInvalidResponse
	}
	return response.CommandResult.Duplicate, nil
}

// ApplyWardrobePreset atomically equips a saved look and returns its items.
func (db *Database) ApplyWardrobePreset(ctx context.Context, guildID, userID, name, requestID string) ([]catalog.WardrobeItem, bool, error) {
	if !validPresetName(name) || requestID == "" {
		return nil, false, ErrInvalidResponse
	}
	response, err := db.executeWardrobePreset(ctx, guildID, userID, "apply", name, requestID)
	if err != nil {
		return nil, false, mapWardrobePresetError(err)
	}
	if !validWardrobePresetResult(response.CommandResult, guildID, userID, name, false) {
		return nil, false, ErrInvalidResponse
	}
	items, ok := convertWardrobeItems(response.CommandResult.WardrobePreset.Items)
	if !ok {
		return nil, false, ErrInvalidResponse
	}
	return items, response.CommandResult.Duplicate, nil
}

// DeleteWardrobePreset removes one saved outfit from the member's guild profile.
func (db *Database) DeleteWardrobePreset(ctx context.Context, guildID, userID, name, requestID string) (bool, error) {
	if !validPresetName(name) || requestID == "" {
		return false, ErrInvalidResponse
	}
	response, err := db.executeWardrobePreset(ctx, guildID, userID, "delete", name, requestID)
	if err != nil {
		return false, mapWardrobePresetError(err)
	}
	if !validWardrobePresetResult(response.CommandResult, guildID, userID, name, true) {
		return false, ErrInvalidResponse
	}
	return response.CommandResult.Duplicate, nil
}

func (db *Database) executeWardrobePreset(ctx context.Context, guildID, userID, action, name, requestID string) (v1.Response, error) {
	if action != "list" && (!validPresetName(name) || requestID == "") {
		return v1.Response{}, ErrInvalidResponse
	}
	request := v1.Request{Operation: "command-execute", Command: "wardrobe", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, PresetAction: action, PresetName: name}
	if action != "list" {
		request.IdempotencyKey = requestID
	}
	response, err := db.do(ctx, request)
	if err != nil {
		return v1.Response{}, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "wardrobe" || response.CommandResult.Kind != "boutique.wardrobe.v1" {
		return v1.Response{}, ErrInvalidResponse
	}
	return response, nil
}

func validWardrobePresetResult(result *v1.CommandResult, guildID, userID, name string, deleted bool) bool {
	if result == nil || result.WardrobePreset == nil || result.WardrobePresets != nil {
		return false
	}
	preset := result.WardrobePreset
	_, validItems := convertWardrobeItems(preset.Items)
	return preset.GuildID == guildID && preset.UserID == userID && preset.Name == name && !preset.At.IsZero() &&
		preset.Deleted == deleted && validItems
}

func mapWardrobePresetError(err error) error {
	if err == nil {
		return nil
	}
	var remote *RemoteError
	if errors.As(err, &remote) && remote.Code == "PRESET_NOT_FOUND" {
		return ErrWardrobePresetNotFound
	}
	return err
}

func convertWardrobeItems(items []v1.WardrobeItem) ([]catalog.WardrobeItem, bool) {
	if len(items) > 16 {
		return nil, false
	}
	converted := make([]catalog.WardrobeItem, len(items))
	for i, item := range items {
		if !validWardrobeSlot(item.Slot) || !validCatalogID(item.ItemID) || !validCatalogLabel(item.Name) || item.EquippedAt.IsZero() ||
			(i > 0 && items[i-1].Slot >= item.Slot) {
			return nil, false
		}
		converted[i] = catalog.WardrobeItem{Slot: item.Slot, ItemID: item.ItemID, Name: item.Name, EquippedAt: item.EquippedAt}
	}
	return converted, true
}

func validPresetName(value string) bool {
	if len(value) == 0 || len(value) > 24 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validWardrobeSlot(value string) bool {
	if len(value) == 0 || len(value) > 16 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validCatalogID(value string) bool {
	if len(value) == 0 || len(value) > 32 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validCatalogLabel(value string) bool {
	if len(value) == 0 || len(value) > 64 || !((value[0] >= 'A' && value[0] <= 'Z') ||
		(value[0] >= 'a' && value[0] <= 'z') || (value[0] >= '0' && value[0] <= '9')) {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			strings.ContainsRune(" _-.'!?+", rune(c))) {
			return false
		}
	}
	return true
}

func (db *Database) executeCommand(ctx context.Context, name, guildID, userID, recipientID string,
	amount int64, idempotencyKey string) (v1.CommandResult, error) {
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: name, Namespace: db.namespace,
		GuildID: guildID, UserID: userID, RecipientID: recipientID, Amount: amount,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) {
			switch remote.Code {
			case "COOLDOWN":
				return v1.CommandResult{}, ErrRewardCooldown
			case "INSUFFICIENT_FUNDS":
				return v1.CommandResult{}, ErrInsufficientFunds
			}
		}
		return v1.CommandResult{}, err
	}
	if response.CommandResult == nil || response.CommandResult.Name != name {
		return v1.CommandResult{}, ErrInvalidResponse
	}
	return *response.CommandResult, nil
}

// MentionResponse retrieves a versioned, data-driven persona response from
// NekoDB. The Discord message ID is kept as the protocol request ID so a
// retried request against the same definition version selects the same text.
func (db *Database) MentionResponse(ctx context.Context, guildID, userID, messageID string) (string, error) {
	return db.MentionResponseForLocale(ctx, guildID, userID, messageID, "")
}

// MentionResponseForLocale retrieves a configured response using the exact
// locale, language-only, and default fallback order defined by NekoDB.
func (db *Database) MentionResponseForLocale(ctx context.Context, guildID, userID, messageID, locale string) (string, error) {
	return db.personaResponseForContext(ctx, guildID, userID, messageID, "mention", locale)
}

// DailyRewardResponse reads a deterministic, operator-managed response
// variant. Templates are rendered by Tori only after strict placeholder checks.
func (db *Database) DailyRewardResponse(ctx context.Context, guildID, userID, requestID, locale string) (string, error) {
	return db.personaResponseForContext(ctx, guildID, userID, requestID, "daily", locale)
}

func (db *Database) personaResponseForContext(ctx context.Context, guildID, userID, requestID, responseContext, locale string) (string, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || !validDiscordID(requestID) || len(locale) > 35 ||
		(responseContext != "mention" && responseContext != "daily") {
		return "", ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "command-execute", Command: "persona-mention",
		Namespace: db.namespace, GuildID: guildID, UserID: userID, ResponseContext: responseContext, ResponseLocale: locale})
	if err != nil {
		return "", err
	}
	result := response.CommandResult
	if result == nil || result.Name != "persona-mention" || result.Kind != "persona.response.v1" ||
		len(result.PersonaResponse) == 0 || len(result.PersonaResponse) > 320 ||
		strings.Contains(result.PersonaResponse, "<@") || strings.Contains(strings.ToLower(result.PersonaResponse), "@everyone") ||
		strings.Contains(strings.ToLower(result.PersonaResponse), "@here") {
		return "", ErrInvalidResponse
	}
	return result.PersonaResponse, nil
}

// Transformation reads or changes only the requesting member's guild-scoped
// cosmetic look. Mutations use Discord's interaction/message ID as a durable
// idempotency key; no Discord profile, role, or nickname is touched.
func (db *Database) Transformation(ctx context.Context, guildID, userID, action, variant, requestID string) (catalog.Transformation, bool, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(userID) || (action != "profile" && action != "set" && action != "restore") ||
		len(variant) > 32 || action == "set" && (!validCatalogID(variant) || requestID == "") || action == "restore" && requestID == "" {
		return catalog.Transformation{}, false, false, ErrInvalidResponse
	}
	idempotencyKey := ""
	if action != "profile" {
		idempotencyKey = requestID
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "transform", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, TransformationAction: action, PresetName: variant, IdempotencyKey: idempotencyKey})
	if err != nil {
		return catalog.Transformation{}, false, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "transform" || result.Kind != "persona.transformation.v1" || result.TransformationActive != (result.Transformation != nil) {
		return catalog.Transformation{}, false, false, ErrInvalidResponse
	}
	if !result.TransformationActive {
		return catalog.Transformation{}, false, result.Duplicate, nil
	}
	item := result.Transformation
	if item.GuildID != guildID || item.UserID != userID || !validCatalogID(item.Variant) || !validCatalogID(item.Ears) ||
		!validCatalogID(item.Tail) || !validCatalogID(item.Outfit) || item.StartedAt.IsZero() || !item.ExpiresAt.After(item.StartedAt) ||
		item.ExpiresAt.Sub(item.StartedAt) > time.Hour {
		return catalog.Transformation{}, false, false, ErrInvalidResponse
	}
	return catalog.Transformation{GuildID: item.GuildID, UserID: item.UserID, Variant: item.Variant, Ears: item.Ears,
		Tail: item.Tail, Outfit: item.Outfit, StartedAt: item.StartedAt, ExpiresAt: item.ExpiresAt}, true, result.Duplicate, nil
}

// ModmailSession reads or updates one guild/member conversation state in NekoDB.
// Mutation request IDs are durable idempotency keys; message text is never sent.
func (db *Database) ModmailSession(ctx context.Context, guildID, actorID, memberID, action, requestID string) (v1.ModmailSession, bool, error) {
	if !validDiscordID(guildID) || !validDiscordID(actorID) || !validDiscordID(memberID) ||
		(action != "get" && action != "receive" && action != "assign" && action != "release" && action != "close" && action != "reopen") ||
		(action == "get" && requestID != "") || (action != "get" && !validDiscordID(requestID)) ||
		(action == "receive" && actorID != memberID) || (action != "receive" && action != "get" && actorID == memberID) {
		return v1.ModmailSession{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, RecipientID: memberID, ModmailAction: action, IdempotencyKey: requestID})
	if err != nil {
		return v1.ModmailSession{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail" || result.Kind != "modmail.session.v1" || result.ModmailSession == nil {
		return v1.ModmailSession{}, false, ErrInvalidResponse
	}
	session := *result.ModmailSession
	if session.GuildID != guildID || session.MemberID != memberID || session.Generation == 0 ||
		(session.State != "open" && session.State != "closed") || session.CreatedAt.IsZero() || session.UpdatedAt.Before(session.CreatedAt) ||
		len(session.RecentEvents) > 32 || (session.AssignedTo != "" && !validDiscordID(session.AssignedTo)) {
		return v1.ModmailSession{}, false, ErrInvalidResponse
	}
	for _, event := range session.RecentEvents {
		if !validDiscordID(event.Actor) || event.At.IsZero() || event.At.After(session.UpdatedAt) {
			return v1.ModmailSession{}, false, ErrInvalidResponse
		}
	}
	return session, result.Duplicate, nil
}

// AppendModmailTranscript stores an already delivered private message using
// its Discord message ID as the durable idempotency key. Transcript bodies are
// opt-in at the bot configuration and NekoDB command-definition layers.
func (db *Database) AppendModmailTranscript(ctx context.Context, guildID, memberID string, generation uint64,
	messageID, actorID, direction, content string) (bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(memberID) || generation == 0 ||
		!validDiscordID(messageID) || !validDiscordID(actorID) ||
		(direction != "member" && direction != "staff") || !validTranscriptContent(content) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-transcript", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, RecipientID: memberID, ModmailAction: "append", ModmailMessageID: messageID,
		ModmailDirection: direction, ModmailContent: content, ModmailGeneration: generation, Limit: 1, IdempotencyKey: messageID})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-transcript" || result.Kind != "modmail.transcript.v1" || result.ModmailTranscript != nil ||
		result.TranscriptPruned != 0 {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// ReadModmailTranscript retrieves one bounded, exact-session page. The caller
// must authorize the staff member and keep the response private.
func (db *Database) ReadModmailTranscript(ctx context.Context, guildID, staffID, memberID string,
	generation uint64, cursor string, limit int) (v1.ModmailTranscriptPage, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(staffID) || !validDiscordID(memberID) ||
		staffID == memberID || generation == 0 || len(cursor) > 256 || limit < 1 || limit > 8 {
		return v1.ModmailTranscriptPage{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-transcript", Namespace: db.namespace,
		GuildID: guildID, UserID: staffID, RecipientID: memberID, ModmailAction: "read", ModmailGeneration: generation,
		ModmailCursor: cursor, Limit: limit})
	if err != nil {
		return v1.ModmailTranscriptPage{}, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-transcript" || result.Kind != "modmail.transcript.v1" || result.ModmailTranscript == nil ||
		result.TranscriptPruned != 0 || len(result.ModmailTranscript.Entries) > limit || len(result.ModmailTranscript.Cursor) > 256 {
		return v1.ModmailTranscriptPage{}, ErrInvalidResponse
	}
	page := *result.ModmailTranscript
	for _, entry := range page.Entries {
		if entry.GuildID != guildID || entry.MemberID != memberID || entry.Generation != generation ||
			!validDiscordID(entry.MessageID) || !validDiscordID(entry.ActorID) ||
			(entry.Direction != "member" && entry.Direction != "staff") || !validTranscriptContent(entry.Content) ||
			entry.CreatedAt.IsZero() || !entry.ExpiresAt.After(entry.CreatedAt) {
			return v1.ModmailTranscriptPage{}, ErrInvalidResponse
		}
	}
	return page, nil
}

// PruneModmailTranscript deletes a single bounded expiry page. Each invocation
// gets its own idempotency identity; continuation cursors must be persisted by
// the caller before the next page is requested.
func (db *Database) PruneModmailTranscript(ctx context.Context, guildID, actorID, cursor string, limit int) (
	v1.ModmailTranscriptPage, int, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || len(cursor) > 256 || limit < 1 || limit > 32 {
		return v1.ModmailTranscriptPage{}, 0, ErrInvalidResponse
	}
	requestID, err := newRequestID()
	if err != nil {
		return v1.ModmailTranscriptPage{}, 0, err
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-transcript", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModmailAction: "prune", ModmailCursor: cursor, Limit: limit,
		IdempotencyKey: "modmail-prune-" + requestID})
	if err != nil {
		return v1.ModmailTranscriptPage{}, 0, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-transcript" || result.Kind != "modmail.transcript.v1" || result.ModmailTranscript == nil ||
		len(result.ModmailTranscript.Entries) != 0 || len(result.ModmailTranscript.Cursor) > 256 ||
		result.TranscriptPruned < 0 || result.TranscriptPruned > limit {
		return v1.ModmailTranscriptPage{}, 0, ErrInvalidResponse
	}
	return *result.ModmailTranscript, result.TranscriptPruned, nil
}

// EnqueueModmailDelivery durably accepts one member DM before any Discord
// post is attempted. Private payload persistence is opt-in at the caller.
func (db *Database) EnqueueModmailDelivery(ctx context.Context, message v1.ModmailDeliveryMessage) (bool, error) {
	if db == nil || !validModmailDeliveryMessage(message) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-outbox", Namespace: db.namespace,
		GuildID: message.GuildID, UserID: message.MemberID, ModmailAction: "enqueue", ModmailDelivery: &message})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-outbox" || result.Kind != "modmail.delivery.v1" ||
		result.ModmailDelivery != nil || result.ModmailAffected != 0 {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// GetModmailDelivery reads one retained record by its Discord message ID.
// Pending and unknown records retain encrypted payloads; delivered records
// retain only the receipt and destination message reference.
func (db *Database) GetModmailDelivery(ctx context.Context, guildID, actorID, messageID string) (v1.ModmailDeliveryItem, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || !validDiscordID(messageID) {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModmailAction: "get", ModmailMessageID: messageID})
	if err != nil {
		return v1.ModmailDeliveryItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-outbox" || result.Kind != "modmail.delivery.v1" || result.Duplicate || result.ModmailAffected != 0 {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	if result.ModmailDelivery == nil {
		return v1.ModmailDeliveryItem{}, false, nil
	}
	item := *result.ModmailDelivery
	if !validModmailDeliveryItem(item, guildID, messageID) {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	return item, true, nil
}

// ClaimModmailDelivery leases the oldest pending message in one guild. A claim
// ID must be a fresh random token and must be reused only to recover that call.
func (db *Database) ClaimModmailDelivery(ctx context.Context, guildID, actorID, claimID string) (v1.ModmailDeliveryItem, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || !validOutboxToken(claimID) {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModmailAction: "claim", ModmailClaimID: claimID})
	if err != nil {
		return v1.ModmailDeliveryItem{}, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-outbox" || result.Kind != "modmail.delivery.v1" || result.Duplicate || result.ModmailAffected != 0 {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	if result.ModmailDelivery == nil {
		return v1.ModmailDeliveryItem{}, false, nil
	}
	item := *result.ModmailDelivery
	if !validModmailDeliveryItem(item, guildID, "") || item.State != "claimed" || item.ClaimID != claimID ||
		!item.ClaimUntil.After(item.EnqueuedAt) {
		return v1.ModmailDeliveryItem{}, false, ErrInvalidResponse
	}
	return item, true, nil
}

func validModmailDeliveryItem(item v1.ModmailDeliveryItem, guildID, messageID string) bool {
	digestBytes, digestErr := hex.DecodeString(item.ContentDigest)
	if !validDiscordID(item.Message.GuildID) || item.Message.GuildID != guildID || !validDiscordID(item.Message.MessageID) ||
		messageID != "" && item.Message.MessageID != messageID || !validDiscordID(item.Message.MemberID) ||
		strings.TrimSpace(item.Message.Username) == "" || len(item.Message.Username) > 128 || !utf8.ValidString(item.Message.Username) ||
		item.Message.Timestamp.IsZero() ||
		digestErr != nil || len(digestBytes) != sha256.Size || !item.EnqueuedAt.After(time.Time{}) ||
		!item.ExpiresAt.After(item.EnqueuedAt) {
		return false
	}
	switch item.State {
	case "pending":
		return validModmailDeliveryMessage(item.Message) && validModmailDeliveryDigest(item.Message, item.ContentDigest) && item.ClaimID == "" && item.ClaimUntil.IsZero() &&
			item.ChannelID == "" && item.ChannelMessageID == "" && item.DeliveredAt.IsZero()
	case "claimed":
		return validModmailDeliveryMessage(item.Message) && validModmailDeliveryDigest(item.Message, item.ContentDigest) && validOutboxToken(item.ClaimID) &&
			item.ClaimUntil.After(item.EnqueuedAt) && item.ChannelID == "" && item.ChannelMessageID == "" && item.DeliveredAt.IsZero()
	case "unknown":
		return validModmailDeliveryMessage(item.Message) && validModmailDeliveryDigest(item.Message, item.ContentDigest) && item.ClaimID == "" && item.ClaimUntil.IsZero() &&
			item.ChannelID == "" && item.ChannelMessageID == "" && item.DeliveredAt.IsZero()
	case "delivered":
		return item.Message.Content == "" && len(item.Message.Attachments) == 0 && item.ClaimID == "" && item.ClaimUntil.IsZero() &&
			validDiscordID(item.ChannelID) && validDiscordID(item.ChannelMessageID) && !item.DeliveredAt.Before(item.EnqueuedAt)
	case "expired":
		return item.Message.Content == "" && len(item.Message.Attachments) == 0 && item.ClaimID == "" && item.ClaimUntil.IsZero() &&
			item.ChannelID == "" && item.ChannelMessageID == "" && item.DeliveredAt.IsZero()
	default:
		return false
	}
}

func validModmailDeliveryDigest(message v1.ModmailDeliveryMessage, expected string) bool {
	encoded, err := json.Marshal(message)
	if err != nil {
		return false
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]) == expected
}

// ResolveModmailDelivery records a known delivery, a non-retryable ambiguous
// outcome, or a conclusively unsent claim release.
func (db *Database) ResolveModmailDelivery(ctx context.Context, guildID, actorID, messageID, claimID, action, channelID, channelMessageID string) error {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || !validDiscordID(messageID) || !validOutboxToken(claimID) ||
		(action != "delivered" && action != "unknown" && action != "release") ||
		(action == "delivered" && (!validDiscordID(channelID) || !validDiscordID(channelMessageID))) ||
		(action != "delivered" && (channelID != "" || channelMessageID != "")) {
		return ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModmailAction: action, ModmailMessageID: messageID, ModmailClaimID: claimID,
		ModmailChannelID: channelID, ModmailChannelMessageID: channelMessageID})
	if err != nil {
		return err
	}
	if response.CommandResult == nil || response.CommandResult.Name != "modmail-outbox" ||
		response.CommandResult.Kind != "modmail.delivery.v1" || response.CommandResult.ModmailDelivery != nil ||
		response.CommandResult.ModmailAffected != 0 {
		return ErrInvalidResponse
	}
	return nil
}

// RecoverModmailDeliveries changes expired in-flight claims to unknown; it
// never makes an ambiguous Discord send eligible for automatic redelivery.
func (db *Database) RecoverModmailDeliveries(ctx context.Context, guildID, actorID, requestID string, limit int) (int, error) {
	return db.runModmailOutboxMaintenance(ctx, guildID, actorID, "recover", requestID, limit)
}

// PruneModmailDeliveries removes outbox payloads after their fixed retention.
func (db *Database) PruneModmailDeliveries(ctx context.Context, guildID, actorID, requestID string, limit int) (int, error) {
	return db.runModmailOutboxMaintenance(ctx, guildID, actorID, "prune", requestID, limit)
}

func (db *Database) runModmailOutboxMaintenance(ctx context.Context, guildID, actorID, action, requestID string, limit int) (int, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(actorID) || !validOutboxToken(requestID) || limit < 1 || limit > 64 {
		return 0, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "modmail-outbox", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, ModmailAction: action, IdempotencyKey: requestID, Limit: limit})
	if err != nil {
		return 0, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "modmail-outbox" || result.Kind != "modmail.delivery.v1" ||
		result.ModmailDelivery != nil || result.ModmailAffected < 0 || result.ModmailAffected > limit {
		return 0, ErrInvalidResponse
	}
	return result.ModmailAffected, nil
}

func validModmailDeliveryMessage(message v1.ModmailDeliveryMessage) bool {
	if !validDiscordID(message.GuildID) || !validDiscordID(message.MessageID) || !validDiscordID(message.MemberID) ||
		strings.TrimSpace(message.Username) == "" || len(message.Username) > 128 || !utf8.ValidString(message.Username) ||
		message.Timestamp.IsZero() || len(message.Content) > 8<<10 || len(message.Attachments) > 10 ||
		message.Content == "" && len(message.Attachments) == 0 || message.Content != "" && !validTranscriptContent(message.Content) {
		return false
	}
	for _, attachment := range message.Attachments {
		parsed, err := url.ParseRequestURI(attachment.URL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" ||
			len(attachment.Name) == 0 || len(attachment.Name) > 256 || !utf8.ValidString(attachment.Name) || len(attachment.URL) > 2048 {
			return false
		}
	}
	return true
}

func validOutboxToken(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z') && !(char >= 'A' && char <= 'Z') && !(char >= '0' && char <= '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}

func validTranscriptContent(content string) bool {
	if content == "" || len(content) > 12<<10 || !utf8.ValidString(content) {
		return false
	}
	for _, char := range content {
		if unicode.IsControl(char) && char != '\n' && char != '\r' && char != '\t' {
			return false
		}
	}
	return true
}

func (db *Database) Daily(ctx context.Context, guildID, userID, idempotencyKey string) (int64, int64, uint64, bool, error) {
	claim, err := db.ClaimDaily(ctx, guildID, userID, idempotencyKey)
	if err != nil {
		return 0, 0, 0, false, err
	}
	return claim.Reward, claim.Balance, claim.Streak, claim.Duplicate, nil
}

// SetSocialConsent stores the caller's own guild-scoped preference. A scoped
// key derived from the Discord invocation ID makes an exact replay idempotent;
// an old replay may report a newer current preference after a later change.
func (db *Database) SetSocialConsent(ctx context.Context, guildID, userID string, enabled bool, requestID string) (bool, error) {
	if guildID == "" || userID == "" || requestID == "" {
		return false, ErrInvalidResponse
	}
	correlationID, err := newRequestID()
	if err != nil {
		return false, err
	}
	action := "opt-out"
	if enabled {
		action = "opt-in"
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "social", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, SocialAction: action, RequestID: correlationID,
		IdempotencyKey: socialIdempotencyKey(db.namespace, guildID, userID, requestID)})
	if err != nil {
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "social" || result.Kind != "social.interaction.v1" ||
		result.SocialConsent == nil || result.SocialAction != nil || result.SocialConsent.GuildID != guildID ||
		result.SocialConsent.UserID != userID || (!result.Duplicate && result.SocialConsent.Enabled != enabled) ||
		result.SocialConsent.UpdatedAt.IsZero() {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// ApplySocialAction submits one consent-gated interaction. It deliberately
// stores no message body or presentation text.
func (db *Database) ApplySocialAction(ctx context.Context, guildID, actorID, recipientID, action, requestID string) (bool, error) {
	if guildID == "" || actorID == "" || recipientID == "" || actorID == recipientID || requestID == "" ||
		(action != "hug" && action != "boop" && action != "compliment" && action != "highfive") {
		return false, ErrInvalidResponse
	}
	correlationID, err := newRequestID()
	if err != nil {
		return false, err
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "social", Namespace: db.namespace,
		GuildID: guildID, UserID: actorID, RecipientID: recipientID, SocialAction: action,
		RequestID: correlationID, IdempotencyKey: socialIdempotencyKey(db.namespace, guildID, actorID, requestID)})
	if err != nil {
		var remote *RemoteError
		if errors.As(err, &remote) {
			switch remote.Code {
			case "CONSENT_REQUIRED":
				return false, ErrSocialConsentRequired
			case "COOLDOWN":
				return false, ErrSocialCooldown
			}
		}
		return false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "social" || result.Kind != "social.interaction.v1" || result.SocialAction == nil ||
		result.SocialConsent != nil || result.SocialAction.GuildID != guildID || result.SocialAction.ActorID != actorID ||
		result.SocialAction.RecipientID != recipientID || result.SocialAction.Action != action || result.SocialAction.OccurredAt.IsZero() {
		return false, ErrInvalidResponse
	}
	return result.Duplicate, nil
}

// Relationship reads or changes the caller's guild-scoped relationship.
// Mutations use a durable key derived from the Discord invocation ID.
func (db *Database) Relationship(ctx context.Context, guildID, userID, recipientID, action, requestID string) (v1.RelationshipResult, bool, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validDiscordID(userID) ||
		(action != "get" && action != "propose" && action != "accept" && action != "decline" && action != "cancel" && action != "divorce") ||
		(action == "get" && (recipientID != "" || requestID != "")) ||
		(action == "propose" && (!validDiscordID(recipientID) || recipientID == userID || requestID == "")) ||
		(action != "get" && action != "propose" && requestID == "") ||
		(action != "propose" && recipientID != "" && (!validDiscordID(recipientID) || recipientID == userID)) {
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	correlationID, err := newRequestID()
	if err != nil {
		return v1.RelationshipResult{}, false, false, err
	}
	idempotencyKey := ""
	if action != "get" {
		idempotencyKey = relationshipIdempotencyKey(db.namespace, guildID, userID, requestID)
	}
	response, err := db.do(ctx, v1.Request{Operation: "command-execute", Command: "relationship", Namespace: db.namespace,
		GuildID: guildID, UserID: userID, RecipientID: recipientID, RelationshipAction: action,
		RequestID: correlationID, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.RelationshipResult{}, false, false, err
	}
	result := response.CommandResult
	if result == nil || result.Name != "relationship" || result.Kind != "social.relationship.v1" || result.SocialAction != nil ||
		result.SocialConsent != nil {
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	if result.Relationship == nil {
		if action == "get" && !result.Duplicate {
			return v1.RelationshipResult{}, false, false, nil
		}
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	item := result.Relationship
	if item.GuildID != guildID || item.ID == "" || len(item.ID) > 128 ||
		!validDiscordID(item.ProposerID) || !validDiscordID(item.RecipientID) || item.ProposerID == item.RecipientID ||
		item.ProposedAt.IsZero() || (item.Status != "pending" && item.Status != "married" && item.Status != "declined" && item.Status != "cancelled" && item.Status != "divorced") ||
		(action == "get" && item.ProposerID != userID && item.RecipientID != userID) {
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	if (item.Status == "pending" || item.Status == "married") && item.EndedAt.IsZero() == false {
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	if (item.Status == "married" && item.RespondedAt.IsZero()) ||
		((item.Status == "declined" || item.Status == "cancelled" || item.Status == "divorced") && item.EndedAt.IsZero()) {
		return v1.RelationshipResult{}, false, false, ErrInvalidResponse
	}
	return *item, true, result.Duplicate, nil
}

func relationshipIdempotencyKey(namespace, guildID, userID, invocationID string) string {
	digest := sha256.Sum256([]byte(namespace + "\x00" + guildID + "\x00" + userID + "\x00" + invocationID))
	return hex.EncodeToString(digest[:])
}

func socialIdempotencyKey(namespace, guildID, actorID, invocationID string) string {
	digest := sha256.Sum256([]byte(namespace + "\x00" + guildID + "\x00" + actorID + "\x00" + invocationID))
	return hex.EncodeToString(digest[:])
}

func (db *Database) do(ctx context.Context, request v1.Request) (v1.Response, error) {
	if db == nil || db.client == nil || ctx == nil {
		return v1.Response{}, errors.New("Neko-Tori NekoDB client is unavailable")
	}
	request.Version = v1.Version
	if request.RequestID == "" {
		requestID, err := newRequestID()
		if err != nil {
			return v1.Response{}, err
		}
		request.RequestID = requestID
	}
	response, err := db.client.Do(ctx, request)
	if err != nil {
		return v1.Response{}, err
	}
	if !response.OK {
		return v1.Response{}, &RemoteError{Code: response.Code}
	}
	return response, nil
}

func writeResult(response v1.Response) (WriteResult, error) {
	if response.Receipt == nil || response.Receipt.Sequence == 0 || response.Receipt.Digest == "" {
		return WriteResult{}, ErrInvalidResponse
	}
	return WriteResult{Duplicate: response.Duplicate, Sequence: response.Receipt.Sequence,
		Digest: response.Receipt.Digest}, nil
}

func newRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("unable to generate NekoDB request ID")
	}
	return hex.EncodeToString(id[:]), nil
}
