package fn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// SecretStore keeps values beyond a run, for the functions secret.get, secret.set and
// secret.delete: e.g. a session cookie that one run logs in for and later runs (of the same
// or other workflows) reuse. The program that runs the workflow provides it with
// Coda.SetSecretStore, e.g. backed by a server; values are any JSON but null.
//
// Implementations must be safe for concurrent use: async operations call them in parallel.
type SecretStore interface {
	// Get returns the value of key, or an error wrapping ErrSecretNotFound if there is none
	// (or it expired).
	Get(ctx context.Context, key string) (json.RawMessage, error)
	// Set stores the value under key, replacing any value it had. A positive ttl makes it
	// expire after that time; 0 leaves it to the store (e.g. its default, or never).
	Set(ctx context.Context, key string, value json.RawMessage, ttl time.Duration) error
	// Delete removes key and reports whether it existed.
	Delete(ctx context.Context, key string) (bool, error)
}

var (
	// ErrSecretNotFound is returned (wrapped) by SecretStore.Get for a missing key.
	ErrSecretNotFound = errors.New("secret not found")
	// ErrNoSecretStore fails the secret functions of a run without a SecretStore.
	ErrNoSecretStore = errors.New("no secret store: the program running the workflow does not provide one (Coda.SetSecretStore)")
)

// MaxSecretKeyLength is the longest key of the secret functions.
const MaxSecretKeyLength = 255

type secretStoreKey struct{}

// WithSecretStore returns a context whose functions use store. The engine sets it for every
// call of a function when the run has a SecretStore.
func WithSecretStore(ctx context.Context, store SecretStore) context.Context {
	return context.WithValue(ctx, secretStoreKey{}, store)
}

// SecretStoreFrom returns the SecretStore of the run the function executes for, or nil.
func SecretStoreFrom(ctx context.Context) SecretStore {
	store, _ := ctx.Value(secretStoreKey{}).(SecretStore)
	return store
}

type fnSecret struct {
	category FnCategory
}

func (f *fnSecret) init(fn *Fn) {
	key := FnParameter{Name: "key", Description: fmt.Sprintf("Name of the secret, 1 to %d characters", MaxSecretKeyLength), Mandatory: true}
	fn.register("secret.get", &FnEntry{
		Handler:     f.get,
		LogName:     logNameWithKey("get secret"),
		Name:        "Get Secret",
		Description: `Loads a value kept beyond the run by secret.set. Put it into the secrets with the operation's "secret" field, so it stays out of the output and the logs. Fails if there is none, unless a default is given`,
		Category:    f.category,
		Parameters: []FnParameter{
			key,
			{Name: "default", Description: "Returned instead of failing if the secret does not exist or expired", Type: "any"},
		},
	})
	fn.register("secret.set", &FnEntry{
		Handler:     f.set,
		LogName:     logNameWithKey("set secret"),
		Name:        "Set Secret",
		Description: "Keeps a value beyond the run, for this and other workflows: secret.get loads it. Any JSON value but null; replaces the value the key had",
		Category:    f.category,
		Parameters: []FnParameter{
			key,
			{Name: "value", Description: "The value: a string, number, boolean, object or array", Mandatory: true, Type: "any"},
			{Name: "ttl", Description: "Seconds until the secret expires (default: as the secret store decides)", Type: "integer"},
		},
	})
	fn.register("secret.delete", &FnEntry{
		Handler:     f.delete,
		LogName:     logNameWithKey("delete secret"),
		Name:        "Delete Secret",
		Description: "Removes a value kept by secret.set; returns whether it existed",
		Category:    f.category,
		Parameters:  []FnParameter{key},
	})
}

type secretParams struct {
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
	Default json.RawMessage `json:"default"`
	TTL     int64           `json:"ttl"`
}

// secretCall parses the params and returns the run's store.
func secretCall(ctx context.Context, j json.RawMessage) (SecretStore, *secretParams, error) {
	var params secretParams
	if err := json.Unmarshal(j, &params); err != nil {
		return nil, nil, errors.New("failed to unmarshal parameters, invalid parameters: " + err.Error())
	}
	if err := checkSecretKey(params.Key); err != nil {
		return nil, nil, err
	}
	store := SecretStoreFrom(ctx)
	if store == nil {
		return nil, nil, ErrNoSecretStore
	}
	return store, &params, nil
}

func checkSecretKey(key string) error {
	if key == "" || len(key) > MaxSecretKeyLength || strings.TrimSpace(key) != key {
		return fmt.Errorf("the key must have 1 to %d characters, without leading or trailing spaces", MaxSecretKeyLength)
	}
	return nil
}

func (f *fnSecret) get(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	store, params, err := secretCall(ctx, j)
	if err != nil {
		return nil, err
	}
	value, err := store.Get(ctx, params.Key)
	if errors.Is(err, ErrSecretNotFound) {
		if params.Default != nil {
			Logf(ctx, LogDebug, "secret %q not found: using the default", params.Key)
			return params.Default, nil
		}
		return nil, fmt.Errorf("secret %q not found", params.Key)
	}
	if err != nil {
		return nil, fmt.Errorf("loading secret %q: %w", params.Key, err)
	}
	return value, nil
}

func (f *fnSecret) set(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	store, params, err := secretCall(ctx, j)
	if err != nil {
		return nil, err
	}
	if isNull(params.Value) {
		return nil, fmt.Errorf("the value of secret %q is null: give a value (or use secret.delete)", params.Key)
	}
	if params.TTL < 0 {
		return nil, errors.New("ttl must not be negative")
	}
	if err := store.Set(ctx, params.Key, params.Value, time.Duration(params.TTL)*time.Second); err != nil {
		return nil, fmt.Errorf("storing secret %q: %w", params.Key, err)
	}
	return nil, nil
}

func (f *fnSecret) delete(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	store, params, err := secretCall(ctx, j)
	if err != nil {
		return nil, err
	}
	existed, err := store.Delete(ctx, params.Key)
	if err != nil {
		return nil, fmt.Errorf("deleting secret %q: %w", params.Key, err)
	}
	return json.Marshal(existed)
}

// logNameWithKey names a call after its key, e.g. "get secret: session".
func logNameWithKey(prefix string) func(json.RawMessage) string {
	return func(j json.RawMessage) string {
		var params struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(j, &params) != nil || params.Key == "" {
			return ""
		}
		return prefix + ": " + params.Key
	}
}

func isNull(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

// MemorySecretStore is a SecretStore in memory: values live as long as the store, e.g. for
// tests or programs that run several workflows in one process. Safe for concurrent use.
type MemorySecretStore struct {
	mu      sync.Mutex
	entries map[string]memorySecret
	// DefaultTTL applies to Set without ttl; 0: such values never expire.
	DefaultTTL time.Duration
	now        func() time.Time
}

type memorySecret struct {
	value   json.RawMessage
	expires time.Time // zero: never
}

// NewMemorySecretStore creates an empty MemorySecretStore.
func NewMemorySecretStore() *MemorySecretStore {
	return &MemorySecretStore{entries: map[string]memorySecret{}, now: time.Now}
}

// Get implements SecretStore.
func (s *MemorySecretStore) Get(_ context.Context, key string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if ok && !e.expires.IsZero() && !s.now().Before(e.expires) {
		delete(s.entries, key)
		ok = false
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSecretNotFound, key)
	}
	return append(json.RawMessage(nil), e.value...), nil
}

// Set implements SecretStore.
func (s *MemorySecretStore) Set(_ context.Context, key string, value json.RawMessage, ttl time.Duration) error {
	if isNull(value) || !json.Valid(value) {
		return errors.New("the value must be JSON other than null")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ttl <= 0 {
		ttl = s.DefaultTTL
	}
	e := memorySecret{value: append(json.RawMessage(nil), value...)}
	if ttl > 0 {
		e.expires = s.now().Add(ttl)
	}
	s.entries[key] = e
	return nil
}

// Delete implements SecretStore.
func (s *MemorySecretStore) Delete(_ context.Context, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	delete(s.entries, key)
	return ok && (e.expires.IsZero() || s.now().Before(e.expires)), nil
}
