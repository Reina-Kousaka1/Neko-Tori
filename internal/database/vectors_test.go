package database

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	v1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func TestVectorAdapterBindsNamespaceGuildAndValidatesResults(t *testing.T) {
	const guildID = "223456789012345678"
	requester := &responseRequester{response: v1.Response{Version: v1.Version, OK: true, Duplicate: true,
		Receipt:          &v1.Receipt{Sequence: 4, Digest: "receipt-digest"},
		VectorCollection: &v1.VectorCollection{Name: "profiles", GuildID: guildID, Dimensions: 3}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	collection, duplicate, err := db.CreateVectorCollection(context.Background(), guildID, "profiles", 3, "request-1", "idem-1")
	if err != nil || !duplicate || collection.Count != 0 {
		t.Fatalf("collection=%+v duplicate=%v err=%v", collection, duplicate, err)
	}
	request := requester.request
	if request.Operation != "vector-collection-create" || request.Namespace != "nekotori" || request.GuildID != guildID ||
		request.VectorCollection != "profiles" || request.VectorDimensions != 3 || request.IdempotencyKey != "idem-1" {
		t.Fatalf("collection request did not bind configured scope: %+v", request)
	}

	updated := time.Now().UTC()
	requester.response = v1.Response{Version: v1.Version, OK: true, Receipt: &v1.Receipt{Sequence: 5, Digest: "write-digest"},
		VectorRecord: &v1.VectorRecord{ID: "member-1", Values: []float32{1, 0, 0}, UpdatedAt: updated}}
	input := []float32{1, 0, 0}
	record, duplicate, err := db.UpsertVector(context.Background(), guildID, "profiles", "member-1", input, "request-2", "idem-2")
	if err != nil || duplicate || !reflect.DeepEqual(record.Values, input) {
		t.Fatalf("record=%+v duplicate=%v err=%v", record, duplicate, err)
	}
	input[0] = 9
	if record.Values[0] != 1 {
		t.Fatal("adapter result aliases caller-owned vector memory")
	}
	if requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID ||
		requester.request.Operation != "vector-upsert" || requester.request.IdempotencyKey != "idem-2" {
		t.Fatalf("upsert request did not preserve namespace, guild, and idempotency: %+v", requester.request)
	}

	requester.response = v1.Response{Version: v1.Version, OK: true, VectorResults: []v1.VectorResult{
		{ID: "a", Score: 0.9}, {ID: "b", Score: 0.5},
	}}
	results, err := db.SearchVectors(context.Background(), guildID, "profiles", []float32{1, 0, 0}, "cosine", 2, "request-3")
	if err != nil || len(results) != 2 || results[0].ID != "a" || requester.request.Namespace != "nekotori" ||
		requester.request.GuildID != guildID || requester.request.Operation != "vector-search" {
		t.Fatalf("search results=%+v request=%+v err=%v", results, requester.request, err)
	}
}

func TestVectorAdapterSurfacesMissingOperationGrant(t *testing.T) {
	requester := &responseRequester{response: v1.Response{Version: v1.Version, OK: false, Code: "FORBIDDEN"}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.SearchVectors(context.Background(), "123456789012345678", "profiles", []float32{1}, "cosine", 1, "request")
	var remoteErr *RemoteError
	if !errors.As(err, &remoteErr) || remoteErr.Code != "FORBIDDEN" || requester.request.Operation != "vector-search" {
		t.Fatalf("missing vector grant error=%v request=%+v", err, requester.request)
	}
}

func TestVectorAdapterRejectsInvalidInputsAndMalformedSearchOrder(t *testing.T) {
	requester := &responseRequester{response: v1.Response{Version: v1.Version, OK: true}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	for name, vector := range map[string][]float32{
		"non-finite": {float32(math.NaN())},
		"zero":       {0, 0},
		"oversized":  {1e13},
	} {
		if _, _, err := db.UpsertVector(context.Background(), "123456789012345678", "profiles", "bad", vector, "request", "idem"); err == nil {
			t.Errorf("%s vector was accepted", name)
		}
	}
	if requester.request.Operation != "" {
		t.Fatalf("invalid vector reached the transport: %+v", requester.request)
	}

	requester.response = v1.Response{Version: v1.Version, OK: true, VectorResults: []v1.VectorResult{
		{ID: "a", Score: 0.5}, {ID: "b", Score: 0.9},
	}}
	if _, err := db.SearchVectors(context.Background(), "123456789012345678", "profiles", []float32{1}, "cosine", 2, "request"); err != ErrInvalidResponse {
		t.Fatalf("unsorted search result error=%v, want ErrInvalidResponse", err)
	}

	requester.response = v1.Response{Version: v1.Version, OK: true, VectorResults: []v1.VectorResult{{ID: "a", Score: 1}, {ID: "a", Score: 0.5}}}
	if _, err := db.SearchVectors(context.Background(), "123456789012345678", "profiles", []float32{1}, "dot", 2, "request"); err != ErrInvalidResponse {
		t.Fatalf("duplicate search IDs error=%v, want ErrInvalidResponse", err)
	}
}
