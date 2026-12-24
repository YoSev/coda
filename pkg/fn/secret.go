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

// SecretStore keeps secrets beyond a run, for the functions secret.get, secret.set and
// secret.delete: e.g. a session cookie that one run logs in for and later runs (of the same
// or other workflows) reuse. The program that runs the workflow provides it with
// Coda.SetSecretStore, e.g. backed by a server; values are any JSON but null.
//
// Implementations must be safe for concurrent use: async operations call them in parallel.
type SecretStore interface {
	// Get returns the value of key and its options (TTL: the time it has left, 0 if it
	// does not expire), or an error wrapping ErrSecretNotFound if there is none (or it
	// expired).
	Get(ctx context.Context, key string) (json.RawMessage, SecretOptions, error)
	// Set stores the value under key, replacing any value and options it had; an error
	// wrapping ErrSecretLocked if it is locked.
	Set(ctx context.Context, key string, value json.RawMessage, opts SecretOptions) error
	// Delete removes key and reports whether it existed; an error wrapping ErrSecretLocked
	// if it is locked.
	Delete(ctx context.Context, key string) (bool, error)
}

// SecretOptions describe a secret of a SecretStore.
type SecretOptions struct {
	// TTL makes the value expire after that time; 0 leaves it to the store (e.g. its
	// default, or never).
	TTL time.Duration
	// Plaintext values are not confidential: people may see them again (e.g. in a server's
	// UI), and they are not masked in the logs. Otherwise the value is encrypted: it can
	// never be revealed, only used by runs, and is masked in the logs.
	Plaintext bool
	// Locked secrets cannot be changed or deleted by runs anymore, only read.
	Locked bool
}

var (
	// ErrSecretNotFound is returned (wrapped) by SecretStore.Get for a missing key.
	ErrSecretNotFound = errors.New("secret not found")
	// ErrSecretLocked is returned (wrapped) by SecretStore.Set and Delete for a locked key.
	ErrSecretLocked = errors.New("secret is locked: runs cannot change it")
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

// CallInfo is what a function tells the engine about its result, besides the result itself.
// The engine puts one into the context of every call (see WithCallInfo).
type CallInfo struct {
	mu        sync.Mutex
	plaintext bool
}

type callInfoKey struct{}

// WithCallInfo returns a context whose function reports to info.
func WithCallInfo(ctx context.Context, info *CallInfo) context.Context {
	return context.WithValue(ctx, callInfoKey{}, info)
}

// CallInfoFrom returns the CallInfo of the call, or nil.
func CallInfoFrom(ctx context.Context) *CallInfo {
	info, _ := ctx.Value(callInfoKey{}).(*CallInfo)
	return info
}

// MarkPlaintext tells the engine that the function's result is not confidential, e.g. a
// plaintext secret loaded by secret.get: written into the secrets (the operation's "secret"
// field), it is not masked in the logs. Results are confidential otherwise.
func MarkPlaintext(ctx context.Context) {
	if info, ok := ctx.Value(callInfoKey{}).(*CallInfo); ok && info != nil {
		info.mu.Lock()
		info.plaintext = true
		info.mu.Unlock()
	}
}

// Reset forgets what the function reported, before it is called again (a retry).
func (i *CallInfo) Reset() {
	i.mu.Lock()
	i.plaintext = false
	i.mu.Unlock()
}

// Plaintext reports whether the function marked its result as not confidential.
func (i *CallInfo) Plaintext() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.plaintext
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
		Description: `Loads a secret kept beyond the run, e.g. by secret.set. Put it into the secrets with the operation's "secret" field, so it stays out of the output (and, unless plaintext, is masked in the logs). Fails if there is none, unless a default is given`,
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
		Description: "Keeps a value beyond the run, for this and other workflows: secret.get loads it. Any JSON value but null; replaces the value and options the secret had. Fails for a locked secret",
		Category:    f.category,
		Parameters: []FnParameter{
			key,
			{Name: "value", Description: "The value: a string, number, boolean, object or array", Mandatory: true, Type: "any"},
			{Name: "ttl", Description: "Seconds until the secret expires (default: as the secret store decides)", Type: "integer"},
			{Name: "plaintext", Description: "Store it as plaintext: people may see it again and it is not masked in the logs. Default false: encrypted, never revealed, masked", Type: "boolean"},
			{Name: "locked", Description: "Lock it: runs can no longer change or delete it, only read it", Type: "boolean"},
		},
	})
	fn.register("secret.delete", &FnEntry{
		Handler:     f.delete,
		LogName:     logNameWithKey("delete secret"),
		Name:        "Delete Secret",
		Description: "Removes a secret; returns whether it existed. Fails for a locked secret",
		Category:    f.category,
		Parameters:  []FnParameter{key},
	})
}

type secretParams struct {
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	Default   json.RawMessage `json:"default"`
	TTL       int64           `json:"ttl"`
	Plaintext bool            `json:"plaintext"`
	Locked    bool            `json:"locked"`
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
	value, opts, err := store.Get(ctx, params.Key)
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
	if opts.Plaintext {
		MarkPlaintext(ctx)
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
	opts := SecretOptions{TTL: time.Duration(params.TTL) * time.Second, Plaintext: params.Plaintext, Locked: params.Locked}
	if err := store.Set(ctx, params.Key, params.Value, opts); err != nil {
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
	opts    SecretOptions // without TTL
	expires time.Time     // zero: never
}

// NewMemorySecretStore creates an empty MemorySecretStore.
func NewMemorySecretStore() *MemorySecretStore {
	return &MemorySecretStore{entries: map[string]memorySecret{}, now: time.Now}
}

// live returns the entry of key unless it expired; under mu.
func (s *MemorySecretStore) live(key string) (memorySecret, bool) {
	e, ok := s.entries[key]
	if ok && !e.expires.IsZero() && !s.now().Before(e.expires) {
		delete(s.entries, key)
		return memorySecret{}, false
	}
	return e, ok
}

// Get implements SecretStore.
func (s *MemorySecretStore) Get(_ context.Context, key string) (json.RawMessage, SecretOptions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.live(key)
	if !ok {
		return nil, SecretOptions{}, fmt.Errorf("%w: %s", ErrSecretNotFound, key)
	}
	opts := e.opts
	if !e.expires.IsZero() {
		opts.TTL = e.expires.Sub(s.now())
	}
	return append(json.RawMessage(nil), e.value...), opts, nil
}

// Set implements SecretStore.
func (s *MemorySecretStore) Set(_ context.Context, key string, value json.RawMessage, opts SecretOptions) error {
	if isNull(value) || !json.Valid(value) {
		return errors.New("the value must be JSON other than null")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.live(key); ok && e.opts.Locked {
		return fmt.Errorf("%w: %s", ErrSecretLocked, key)
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = s.DefaultTTL
	}
	opts.TTL = 0
	e := memorySecret{value: append(json.RawMessage(nil), value...), opts: opts}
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
	e, ok := s.live(key)
	if ok && e.opts.Locked {
		return false, fmt.Errorf("%w: %s", ErrSecretLocked, key)
	}
	delete(s.entries, key)
	return ok, nil
}
