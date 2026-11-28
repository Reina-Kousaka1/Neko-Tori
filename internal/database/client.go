// Package database is Neko-Tori's least-privilege NekoDB protocol adapter.
package database

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	nekodbclient "github.com/Reina-Kousaka1/NekoDB/client"
	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

var (
	ErrRemoteRejected  = errors.New("NekoDB rejected the operation")
	ErrInvalidResponse = errors.New("NekoDB returned an incomplete response")
)

type requester interface {
	Do(context.Context, v1.Request) (v1.Response, error)
}

// Database binds the Neko-Tori process to exactly one explicit namespace.
// The NekoDB principal must independently grant only the needed operations.
type Database struct {
	client    requester
	namespace string
}

type RemoteError struct{ Code string }

func (e *RemoteError) Error() string { return fmt.Sprintf("%v: %s", ErrRemoteRejected, e.Code) }
func (e *RemoteError) Unwrap() error { return ErrRemoteRejected }

type WriteResult struct {
	Duplicate bool
	Sequence  uint64
	Digest    string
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
	return &Database{client: client, namespace: cfg.DatabaseNamespace}, nil
}

// NewWithRequester is intended for focused adapter tests and controlled
// composition; production callers should use New.
func newWithRequester(namespace string, client requester) (*Database, error) {
	if namespace == "" || client == nil {
		return nil, errors.New("Neko-Tori NekoDB configuration is incomplete")
	}
	return &Database{client: client, namespace: namespace}, nil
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
	if response.Stats == nil || !response.Stats.Ready {
		return nil, ErrInvalidResponse
	}
	return response.Stats, nil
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

func (db *Database) Delete(ctx context.Context, key, idempotencyKey string) (WriteResult, error) {
	response, err := db.do(ctx, v1.Request{Operation: "delete", Namespace: db.namespace, Key: key,
		IdempotencyKey: idempotencyKey})
	if err != nil {
		return WriteResult{}, err
	}
	return writeResult(response)
}

func (db *Database) do(ctx context.Context, request v1.Request) (v1.Response, error) {
	if db == nil || db.client == nil || ctx == nil {
		return v1.Response{}, errors.New("Neko-Tori NekoDB client is unavailable")
	}
	request.Version = v1.Version
	requestID, err := newRequestID()
	if err != nil {
		return v1.Response{}, err
	}
	request.RequestID = requestID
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
