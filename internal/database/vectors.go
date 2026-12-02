package database

import (
	"context"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	v1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

// CreateVectorCollection creates a guild-scoped collection using the existing
// authenticated NekoDB client. The server independently checks the operation
// grant and persists the collection through its encrypted storage transaction.
func (db *Database) CreateVectorCollection(ctx context.Context, guildID, name string, dimensions int,
	requestID, idempotencyKey string) (v1.VectorCollection, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validVectorText(name, 32) || dimensions < 1 ||
		dimensions > v1.MaxVectorDimensions || !validIdempotentWrite(requestID, idempotencyKey) {
		return v1.VectorCollection{}, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "vector-collection-create",
		Namespace: db.namespace, GuildID: guildID, VectorCollection: name, VectorDimensions: dimensions,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.VectorCollection{}, false, err
	}
	if response.VectorCollection == nil || response.VectorRecord != nil || len(response.VectorResults) != 0 || !validReceipt(response.Receipt) {
		return v1.VectorCollection{}, false, ErrInvalidResponse
	}
	collection := *response.VectorCollection
	if collection.Name != name || collection.GuildID != guildID || collection.Dimensions != dimensions || collection.Count != 0 {
		return v1.VectorCollection{}, false, ErrInvalidResponse
	}
	return collection, response.Duplicate, nil
}

// UpsertVector stores one finite vector atomically. Reuse the same idempotency
// key after a timeout so an unknown result cannot create a second write.
func (db *Database) UpsertVector(ctx context.Context, guildID, collection, id string, values []float32,
	requestID, idempotencyKey string) (v1.VectorRecord, bool, error) {
	if db == nil || !validDiscordID(guildID) || !validVectorText(collection, 32) || !validVectorText(id, 64) ||
		len(values) < 1 || len(values) > v1.MaxVectorDimensions || !validIdempotentWrite(requestID, idempotencyKey) ||
		!validVectorValues(values) {
		return v1.VectorRecord{}, false, ErrInvalidResponse
	}
	requestValues := append([]float32(nil), values...)
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "vector-upsert", Namespace: db.namespace,
		GuildID: guildID, VectorCollection: collection, VectorID: id, Vector: requestValues, IdempotencyKey: idempotencyKey})
	if err != nil {
		return v1.VectorRecord{}, false, err
	}
	if response.VectorRecord == nil || response.VectorCollection != nil || len(response.VectorResults) != 0 || !validReceipt(response.Receipt) {
		return v1.VectorRecord{}, false, ErrInvalidResponse
	}
	record := *response.VectorRecord
	if record.ID != id || len(record.Values) != len(requestValues) || record.UpdatedAt.IsZero() || !validVectorValues(record.Values) {
		return v1.VectorRecord{}, false, ErrInvalidResponse
	}
	for i := range requestValues {
		if requestValues[i] != record.Values[i] {
			return v1.VectorRecord{}, false, ErrInvalidResponse
		}
	}
	record.Values = append([]float32(nil), record.Values...)
	return record, response.Duplicate, nil
}

// GetVector reads a vector from only the requested guild partition.
func (db *Database) GetVector(ctx context.Context, guildID, collection, id, requestID string) (v1.VectorRecord, error) {
	if db == nil || !validDiscordID(guildID) || !validVectorText(collection, 32) || !validVectorText(id, 64) ||
		!validVectorRequestID(requestID) {
		return v1.VectorRecord{}, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "vector-get", Namespace: db.namespace,
		GuildID: guildID, VectorCollection: collection, VectorID: id})
	if err != nil {
		return v1.VectorRecord{}, err
	}
	if response.VectorRecord == nil || response.VectorCollection != nil || len(response.VectorResults) != 0 || response.Receipt != nil {
		return v1.VectorRecord{}, ErrInvalidResponse
	}
	record := *response.VectorRecord
	if record.ID != id || len(record.Values) < 1 || len(record.Values) > v1.MaxVectorDimensions || record.UpdatedAt.IsZero() ||
		!validVectorValues(record.Values) {
		return v1.VectorRecord{}, ErrInvalidResponse
	}
	record.Values = append([]float32(nil), record.Values...)
	return record, nil
}

// DeleteVector atomically removes a vector. Retries must reuse idempotencyKey.
func (db *Database) DeleteVector(ctx context.Context, guildID, collection, id, requestID,
	idempotencyKey string) (deleted, duplicate bool, err error) {
	if db == nil || !validDiscordID(guildID) || !validVectorText(collection, 32) || !validVectorText(id, 64) ||
		!validIdempotentWrite(requestID, idempotencyKey) {
		return false, false, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "vector-delete", Namespace: db.namespace,
		GuildID: guildID, VectorCollection: collection, VectorID: id, IdempotencyKey: idempotencyKey})
	if err != nil {
		return false, false, err
	}
	if response.VectorCollection != nil || response.VectorRecord != nil || len(response.VectorResults) != 0 || !validReceipt(response.Receipt) {
		return false, false, ErrInvalidResponse
	}
	return response.Found, response.Duplicate, nil
}

// SearchVectors performs exact deterministic top-k search using NekoDB's
// existing encrypted vector store. No embedding model or external service is
// invoked; callers provide vectors produced by their own trusted application.
func (db *Database) SearchVectors(ctx context.Context, guildID, collection string, query []float32,
	metric string, topK int, requestID string) ([]v1.VectorResult, error) {
	if db == nil || !validDiscordID(guildID) || !validVectorText(collection, 32) || len(query) < 1 ||
		len(query) > v1.MaxVectorDimensions || !validVectorValues(query) || !validVectorRequestID(requestID) ||
		(topK < 1 || topK > v1.MaxVectorTopK) || (metric != "cosine" && metric != "dot" && metric != "l2") {
		return nil, ErrInvalidResponse
	}
	response, err := db.do(ctx, v1.Request{RequestID: requestID, Operation: "vector-search", Namespace: db.namespace,
		GuildID: guildID, VectorCollection: collection, Vector: append([]float32(nil), query...), VectorMetric: metric, VectorTopK: topK})
	if err != nil {
		return nil, err
	}
	if response.VectorCollection != nil || response.VectorRecord != nil || response.Receipt != nil || len(response.VectorResults) > topK {
		return nil, ErrInvalidResponse
	}
	seen := make(map[string]struct{}, len(response.VectorResults))
	for i, result := range response.VectorResults {
		if !validVectorText(result.ID, 64) || math.IsNaN(result.Score) || math.IsInf(result.Score, 0) {
			return nil, ErrInvalidResponse
		}
		if _, ok := seen[result.ID]; ok {
			return nil, ErrInvalidResponse
		}
		seen[result.ID] = struct{}{}
		if i == 0 {
			continue
		}
		previous := response.VectorResults[i-1]
		if metric == "l2" {
			if result.Score < previous.Score || (result.Score == previous.Score && result.ID < previous.ID) {
				return nil, ErrInvalidResponse
			}
		} else if result.Score > previous.Score || (result.Score == previous.Score && result.ID < previous.ID) {
			return nil, ErrInvalidResponse
		}
	}
	return append([]v1.VectorResult(nil), response.VectorResults...), nil
}

func validVectorText(value string, maxBytes int) bool {
	return value != "" && len(value) <= maxBytes && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, "\r\n\x00") && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validVectorRequestID(value string) bool { return validVectorText(value, 128) }

func validIdempotentWrite(requestID, idempotencyKey string) bool {
	return validVectorRequestID(requestID) && validVectorRequestID(idempotencyKey)
}

func finiteVector(values []float32) bool {
	for _, value := range values {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return false
		}
	}
	return true
}

func validVectorValues(values []float32) bool {
	if !finiteVector(values) {
		return false
	}
	nonZero := false
	for _, value := range values {
		if math.Abs(float64(value)) > 1e12 {
			return false
		}
		nonZero = nonZero || value != 0
	}
	return nonZero
}

func validReceipt(receipt *v1.Receipt) bool {
	return receipt != nil && receipt.Sequence > 0 && receipt.Digest != ""
}
