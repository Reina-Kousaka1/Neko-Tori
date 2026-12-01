package automod

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

const (
	spoolMagic       = "NTAUTO1\x00"
	spoolMaxEvents   = 2048
	spoolMaxBytes    = 16 << 20
	spoolMaxEventLen = 4096
	spoolReplayBatch = 32
)

// Spool is a bounded encrypted retry queue for content-free AutoMod detections.
// It must live in a private, persistent directory and use a separately stored key.
type Spool struct {
	mu        sync.Mutex
	directory string
	aead      cipher.AEAD
	lockFile  *os.File
}

// OpenSpool opens an existing private directory. It validates every published
// record at startup and fails closed on corruption instead of skipping evidence.
func OpenSpool(directory string, key []byte) (*Spool, error) {
	if !filepath.IsAbs(directory) || len(key) != 32 {
		return nil, errors.New("invalid AutoMod spool configuration")
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("AutoMod spool directory must exist and must not be a symlink")
	}
	if err := validateSpoolDirectory(info); err != nil {
		return nil, errors.New("AutoMod spool directory permissions are too broad")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("unable to initialize AutoMod spool encryption")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errors.New("unable to initialize AutoMod spool authentication")
	}
	lockFile, err := openAndLockSpool(filepath.Join(directory, ".nekotori-spool.lock"))
	if err != nil {
		return nil, errors.New("AutoMod spool is already in use or its lock is unavailable")
	}
	spool := &Spool{directory: directory, aead: aead, lockFile: lockFile}
	if _, err := spool.Pending(); err != nil {
		spool.Close()
		return nil, err
	}
	return spool, nil
}

// Save durably records an event before the worker considers a failed database
// write recoverable. The event identity is the filename and AEAD associated data.
func (s *Spool) Save(event v1.AutoModEvent) error {
	if s == nil || !validDetection(event) {
		return errors.New("invalid AutoMod spool event")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpen(); err != nil {
		return err
	}
	name := spoolName(event)
	path := filepath.Join(s.directory, name)
	if existing, err := s.read(path, name); err == nil {
		if !sameDetection(existing, event) {
			return errors.New("AutoMod spool identity conflict")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("existing AutoMod spool event could not be verified")
	}
	entries, total, err := s.inventoryLocked()
	if err != nil {
		return err
	}
	if entries >= spoolMaxEvents {
		return errors.New("AutoMod spool event limit reached")
	}
	plaintext, err := json.Marshal(event)
	if err != nil || len(plaintext) > spoolMaxEventLen {
		return errors.New("AutoMod spool event exceeds its size limit")
	}
	defer clear(plaintext)
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return errors.New("AutoMod spool random source unavailable")
	}
	ciphertext := s.aead.Seal(nil, nonce, plaintext, []byte(name))
	frame := make([]byte, len(spoolMagic)+len(nonce)+len(ciphertext))
	copy(frame, spoolMagic)
	copy(frame[len(spoolMagic):], nonce)
	copy(frame[len(spoolMagic)+len(nonce):], ciphertext)
	if total+int64(len(frame)) > spoolMaxBytes {
		return errors.New("AutoMod spool byte limit reached")
	}
	tempName, err := randomSpoolTempName(name)
	if err != nil {
		return err
	}
	tempPath := filepath.Join(s.directory, tempName)
	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("unable to create AutoMod spool temporary record")
	}
	if _, err = file.Write(frame); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tempPath)
		return errors.New("unable to durably write AutoMod spool record")
	}
	// Publish without replacing a record from another process.
	if err := publishSpoolRecord(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		if existing, readErr := s.read(path, name); readErr == nil && sameDetection(existing, event) {
			return nil
		}
		return fmt.Errorf("unable to publish AutoMod spool record: %w", err)
	}
	_ = os.Remove(tempPath)
	if err := syncSpoolDirectory(s.directory); err != nil {
		return errors.New("AutoMod spool publication durability is unknown")
	}
	return nil
}

// Pending returns verified events in deterministic filename order.
func (s *Spool) Pending() ([]v1.AutoModEvent, error) {
	return s.pendingLimit(spoolMaxEvents)
}

// NextBatch returns a bounded page so a large outage backlog cannot monopolize
// the single AutoMod worker or starve fresh gateway messages.
func (s *Spool) NextBatch() ([]v1.AutoModEvent, error) {
	return s.pendingLimit(spoolReplayBatch)
}

func (s *Spool) pendingLimit(limit int) ([]v1.AutoModEvent, error) {
	if s == nil {
		return nil, errors.New("AutoMod spool is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	entries, _, err := s.inventoryLocked()
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, errors.New("unable to read AutoMod spool")
	}
	names := make([]string, 0, entries)
	for _, entry := range dirEntries {
		if isSpoolRecord(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if limit <= 0 {
		return nil, errors.New("invalid AutoMod spool page size")
	}
	if len(names) > limit {
		names = names[:limit]
	}
	result := make([]v1.AutoModEvent, 0, len(names))
	for _, name := range names {
		event, err := s.read(filepath.Join(s.directory, name), name)
		if err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	return result, nil
}

// Count reports the bounded number of sealed records without decrypting them.
func (s *Spool) Count() (uint64, error) {
	if s == nil {
		return 0, errors.New("AutoMod spool is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpen(); err != nil {
		return 0, err
	}
	count, _, err := s.inventoryLocked()
	return uint64(count), err
}

// Ack removes an event only after NekoDB confirms the original idempotent write.
func (s *Spool) Ack(event v1.AutoModEvent) error {
	if s == nil || !validDetection(event) {
		return errors.New("invalid AutoMod spool acknowledgment")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpen(); err != nil {
		return err
	}
	name := spoolName(event)
	stored, err := s.read(filepath.Join(s.directory, name), name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !sameDetection(stored, event) {
		return errors.New("AutoMod spool acknowledgment did not match a verified event")
	}
	if err := os.Remove(filepath.Join(s.directory, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("unable to remove acknowledged AutoMod spool event")
	}
	if err := syncSpoolDirectory(s.directory); err != nil {
		return errors.New("AutoMod spool acknowledgment durability is unknown")
	}
	return nil
}

// Close releases the in-memory cipher state when the worker is stopped.
func (s *Spool) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.aead = nil
	if s.lockFile != nil {
		_ = closeSpoolLock(s.lockFile)
		s.lockFile = nil
	}
	s.mu.Unlock()
}

func (s *Spool) inventoryLocked() (int, int64, error) {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return 0, 0, errors.New("unable to inspect AutoMod spool")
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pending-") && strings.HasSuffix(entry.Name(), ".tmp") {
			if err := s.recoverTemporaryLocked(entry.Name()); err != nil {
				return 0, 0, err
			}
		}
	}
	entries, err = os.ReadDir(s.directory)
	if err != nil {
		return 0, 0, errors.New("unable to inspect AutoMod spool")
	}
	var count int
	var total int64
	for _, entry := range entries {
		if !isSpoolRecord(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return 0, 0, errors.New("AutoMod spool contains an invalid record file")
		}
		if info.Size() < int64(len(spoolMagic)+s.aead.NonceSize()+s.aead.Overhead()) ||
			info.Size() > spoolMaxEventLen+int64(len(spoolMagic)+s.aead.NonceSize()+s.aead.Overhead()) {
			return 0, 0, errors.New("AutoMod spool record size is invalid")
		}
		count++
		total += info.Size()
	}
	if count > spoolMaxEvents || total > spoolMaxBytes {
		return 0, 0, errors.New("AutoMod spool exceeds its configured bounds")
	}
	return count, total, nil
}

func (s *Spool) recoverTemporaryLocked(tempName string) error {
	parts := strings.Split(tempName, "-")
	if len(parts) != 3 || len(parts[1]) != 64 || len(parts[2]) != 36 || !strings.HasSuffix(parts[2], ".tmp") {
		return errors.New("AutoMod spool contains an unrecognized interrupted temporary record")
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return errors.New("AutoMod spool contains an unrecognized interrupted temporary record")
	}
	finalName := "event-" + parts[1] + ".sealed"
	event, err := s.read(filepath.Join(s.directory, tempName), finalName)
	if err != nil || spoolName(event) != finalName {
		return errors.New("interrupted AutoMod spool record failed authentication; preserve it for inspection")
	}
	tempPath, finalPath := filepath.Join(s.directory, tempName), filepath.Join(s.directory, finalName)
	if err := publishSpoolRecord(tempPath, finalPath); err != nil {
		existing, readErr := s.read(finalPath, finalName)
		if readErr != nil || !sameDetection(existing, event) {
			return errors.New("interrupted AutoMod spool publication conflicts with an existing record")
		}
	}
	if err := os.Remove(tempPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("unable to finish AutoMod spool recovery")
	}
	if err := syncSpoolDirectory(s.directory); err != nil {
		return errors.New("AutoMod spool recovery durability is unknown")
	}
	return nil
}

func (s *Spool) read(path, name string) (v1.AutoModEvent, error) {
	var zero v1.AutoModEvent
	if s.aead == nil {
		return zero, errors.New("AutoMod spool is closed")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return zero, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > spoolMaxEventLen+128 {
		return zero, errors.New("invalid AutoMod spool record")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) < len(spoolMagic)+s.aead.NonceSize()+s.aead.Overhead() || string(data[:len(spoolMagic)]) != spoolMagic {
		return zero, errors.New("invalid AutoMod spool record")
	}
	defer clear(data)
	nonceStart := len(spoolMagic)
	nonceEnd := nonceStart + s.aead.NonceSize()
	plaintext, err := s.aead.Open(nil, data[nonceStart:nonceEnd], data[nonceEnd:], []byte(name))
	if err != nil || len(plaintext) > spoolMaxEventLen {
		return zero, errors.New("AutoMod spool authentication failed")
	}
	defer clear(plaintext)
	var event v1.AutoModEvent
	if err := json.Unmarshal(plaintext, &event); err != nil || !validDetection(event) || spoolName(event) != name {
		return zero, errors.New("AutoMod spool event is invalid")
	}
	return event, nil
}

func (s *Spool) checkOpen() error {
	if s == nil || s.aead == nil {
		return errors.New("AutoMod spool is closed")
	}
	return nil
}

func validDetection(event v1.AutoModEvent) bool {
	return decimalID(event.GuildID) && decimalID(event.ChannelID) && decimalID(event.UserID) &&
		decimalID(event.MessageID) && (event.RuleID == "mention-burst" || event.RuleID == "invite-link" || event.RuleID == "repeated-message") &&
		!event.ObservedAt.IsZero() && event.Ordinal == 0
}

func sameDetection(left, right v1.AutoModEvent) bool {
	return left.GuildID == right.GuildID && left.MessageID == right.MessageID && left.ChannelID == right.ChannelID &&
		left.UserID == right.UserID && left.RuleID == right.RuleID && left.ObservedAt.Equal(right.ObservedAt)
}

func spoolName(event v1.AutoModEvent) string {
	identity := event.GuildID + "\x00" + event.MessageID + "\x00" + event.RuleID
	digest := sha256.Sum256([]byte(identity))
	return "event-" + hex.EncodeToString(digest[:]) + ".sealed"
}

func isSpoolRecord(name string) bool {
	return strings.HasPrefix(name, "event-") && strings.HasSuffix(name, ".sealed")
}

func randomSpoolTempName(finalName string) (string, error) {
	var random [16]byte
	if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
		return "", fmt.Errorf("AutoMod spool random source unavailable")
	}
	identity := strings.TrimSuffix(strings.TrimPrefix(finalName, "event-"), ".sealed")
	return fmt.Sprintf(".pending-%s-%x.tmp", identity, random[:]), nil
}
