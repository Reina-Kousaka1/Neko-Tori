package database

import (
	"context"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

// HashGet reads one field from a guild-scoped persistent hash.
func (db *Database) HashGet(ctx context.Context, guildID, name, field string) ([]byte, bool, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || !validSortedSetName(field) {
		return nil, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "hash-read", DataTypeAction: "get", Namespace: db.namespace,
		GuildID: guildID, Key: name, Member: field})
	if err != nil {
		return nil, false, err
	}
	if response.Receipt != nil || response.Changed != nil || response.Members != nil || response.ListLength != nil || response.Counter != nil {
		return nil, false, ErrInvalidResponse
	}
	return append([]byte(nil), response.Value...), response.Found, nil
}

// HashSet writes one field. Reuse idempotencyKey only with the same field/value.
func (db *Database) HashSet(ctx context.Context, guildID, name, field string, value []byte, idempotencyKey string) (WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || !validSortedSetName(field) || idempotencyKey == "" || len(value) > 64<<10 {
		return WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "hash-write", DataTypeAction: "set", Namespace: db.namespace,
		GuildID: guildID, Key: name, Member: field, Value: append([]byte(nil), value...), IdempotencyKey: idempotencyKey})
	if err != nil {
		return WriteResult{}, err
	}
	if response.Changed == nil || !*response.Changed || response.Members != nil || response.ListLength != nil {
		return WriteResult{}, ErrInvalidResponse
	}
	return writeResult(response)
}

// HashDelete atomically removes a field and returns whether it existed at commit.
func (db *Database) HashDelete(ctx context.Context, guildID, name, field, idempotencyKey string) (bool, WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || !validSortedSetName(field) || idempotencyKey == "" {
		return false, WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "hash-write", DataTypeAction: "delete", Namespace: db.namespace,
		GuildID: guildID, Key: name, Member: field, IdempotencyKey: idempotencyKey})
	if err != nil {
		return false, WriteResult{}, err
	}
	if response.Changed == nil || response.Members != nil || response.ListLength != nil {
		return false, WriteResult{}, ErrInvalidResponse
	}
	result, err := writeResult(response)
	return *response.Changed, result, err
}

// SetAdd inserts a member with a durable idempotency receipt.
func (db *Database) SetAdd(ctx context.Context, guildID, name, member, idempotencyKey string) (bool, WriteResult, error) {
	return db.setMutation(ctx, guildID, name, member, "add", idempotencyKey)
}

// SetRemove deletes a member with a durable idempotency receipt.
func (db *Database) SetRemove(ctx context.Context, guildID, name, member, idempotencyKey string) (bool, WriteResult, error) {
	return db.setMutation(ctx, guildID, name, member, "remove", idempotencyKey)
}

func (db *Database) setMutation(ctx context.Context, guildID, name, member, action, idempotencyKey string) (bool, WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || !validSortedSetName(member) || idempotencyKey == "" {
		return false, WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "set-write", DataTypeAction: action, Namespace: db.namespace,
		GuildID: guildID, Key: name, Member: member, IdempotencyKey: idempotencyKey})
	if err != nil {
		return false, WriteResult{}, err
	}
	if response.Changed == nil || response.Members != nil || response.ListLength != nil {
		return false, WriteResult{}, ErrInvalidResponse
	}
	result, err := writeResult(response)
	return *response.Changed, result, err
}

// SetContains performs one guild-scoped membership check.
func (db *Database) SetContains(ctx context.Context, guildID, name, member string) (bool, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || !validSortedSetName(member) {
		return false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "set-read", DataTypeAction: "contains", Namespace: db.namespace,
		GuildID: guildID, Key: name, Member: member})
	if err != nil {
		return false, err
	}
	if response.SetExists == nil || response.Members != nil || response.Changed != nil || response.Receipt != nil {
		return false, ErrInvalidResponse
	}
	return *response.SetExists, nil
}

// SetMembers returns a canonical sorted copy of the bounded persistent set.
func (db *Database) SetMembers(ctx context.Context, guildID, name string) ([]string, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "set-read", DataTypeAction: "members", Namespace: db.namespace,
		GuildID: guildID, Key: name})
	if err != nil {
		return nil, err
	}
	if response.Members == nil || len(*response.Members) > 256 || response.Changed != nil || response.Receipt != nil {
		return nil, ErrInvalidResponse
	}
	return append([]string(nil), (*response.Members)...), nil
}

// ListLength reads the current bounded list length.
func (db *Database) ListLength(ctx context.Context, guildID, name string) (int, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) {
		return 0, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "list-read", DataTypeAction: "length", Namespace: db.namespace,
		GuildID: guildID, Key: name})
	if err != nil {
		return 0, err
	}
	if response.ListLength == nil || *response.ListLength < 0 || *response.ListLength > 256 || response.Counter != nil || response.Changed != nil {
		return 0, ErrInvalidResponse
	}
	return *response.ListLength, nil
}

// ListGet reads one zero-based item and distinguishes an absent index.
func (db *Database) ListGet(ctx context.Context, guildID, name string, index int64) ([]byte, bool, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || index < 0 {
		return nil, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "list-read", DataTypeAction: "get", Namespace: db.namespace,
		GuildID: guildID, Key: name, Amount: index})
	if err != nil {
		return nil, false, err
	}
	if response.Receipt != nil || response.Changed != nil || response.ListLength != nil {
		return nil, false, ErrInvalidResponse
	}
	return append([]byte(nil), response.Value...), response.Found, nil
}

// ListPushBack appends one item and returns its durable idempotency receipt.
func (db *Database) ListPushBack(ctx context.Context, guildID, name string, value []byte, idempotencyKey string) (WriteResult, error) {
	return db.listPush(ctx, guildID, name, "push-back", value, idempotencyKey)
}

// ListPushFront prepends one item and returns its durable idempotency receipt.
func (db *Database) ListPushFront(ctx context.Context, guildID, name string, value []byte, idempotencyKey string) (WriteResult, error) {
	return db.listPush(ctx, guildID, name, "push-front", value, idempotencyKey)
}

func (db *Database) listPush(ctx context.Context, guildID, name, action string, value []byte, idempotencyKey string) (WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || len(value) > 64<<10 || idempotencyKey == "" {
		return WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "list-write", DataTypeAction: action, Namespace: db.namespace,
		GuildID: guildID, Key: name, Value: append([]byte(nil), value...), IdempotencyKey: idempotencyKey})
	if err != nil {
		return WriteResult{}, err
	}
	if response.Changed == nil || !*response.Changed || response.Members != nil || response.ListLength != nil {
		return WriteResult{}, ErrInvalidResponse
	}
	return writeResult(response)
}

// ListPopFront removes the first item and returns the stable result on retries.
func (db *Database) ListPopFront(ctx context.Context, guildID, name, idempotencyKey string) ([]byte, bool, WriteResult, error) {
	return db.listPop(ctx, guildID, name, "pop-front", idempotencyKey)
}

// ListPopBack removes the last item and returns the stable result on retries.
func (db *Database) ListPopBack(ctx context.Context, guildID, name, idempotencyKey string) ([]byte, bool, WriteResult, error) {
	return db.listPop(ctx, guildID, name, "pop-back", idempotencyKey)
}

func (db *Database) listPop(ctx context.Context, guildID, name, action, idempotencyKey string) ([]byte, bool, WriteResult, error) {
	if !validDiscordID(guildID) || !validSortedSetName(name) || idempotencyKey == "" {
		return nil, false, WriteResult{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{Operation: "list-write", DataTypeAction: action, Namespace: db.namespace,
		GuildID: guildID, Key: name, IdempotencyKey: idempotencyKey})
	if err != nil {
		return nil, false, WriteResult{}, err
	}
	if response.Members != nil || response.ListLength != nil || response.SetChanged != nil {
		return nil, false, WriteResult{}, ErrInvalidResponse
	}
	result, err := writeResult(response)
	return append([]byte(nil), response.Value...), response.Found, result, err
}
