package fn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
)

// FnEnv is a read-only snapshot of the run's state at the time an operation
// starts. Handlers must not modify it; results only reach the store via the
// operation's "store" property.
type FnEnv struct {
	Store   map[string]json.RawMessage
	Secrets map[string]json.RawMessage
	// PlaintextSecrets are the paths of the secrets that are not confidential, see
	// RedactConfidential.
	PlaintextSecrets []string
}

// Handler implements a function. params holds the operation's parameters
// with all variables already resolved; the returned JSON is written to the
// store if the operation has a "store" property. Returning an error fails
// the operation, which then follows its "onFail" link.
//
// ctx is canceled when the run is canceled or the operation's timeout
// expires: long-running handlers must watch it and return ctx.Err().
type Handler func(ctx context.Context, params json.RawMessage) (json.RawMessage, error)

// EnvHandler is a Handler that also receives a snapshot of the run's store
// and secrets.
type EnvHandler func(ctx context.Context, env *FnEnv, params json.RawMessage) (json.RawMessage, error)

// FnEntry describes a function workflows can call as an operation's
// "action". Exactly one of Handler and EnvHandler must be set.
type FnEntry struct {
	Handler Handler
	// EnvHandler is used instead of Handler when set, for functions that need
	// access to the run's store or secrets.
	EnvHandler EnvHandler
	// LogName optionally names a specific call in the logs, based on its
	// resolved params. An empty result falls back to Name.
	LogName func(json.RawMessage) string
	// Name is a short, human-readable name, e.g. "HTTP Request".
	Name string
	// Description says what the function does, e.g. for a workflow builder.
	Description string
	// Category groups functions; a category can be disabled per run with
	// Coda.Blacklist.
	Category FnCategory
	// Parameters are the accepted keys of "params". They are turned into the
	// workflow JSON schema: unknown keys, missing mandatory keys and wrong
	// types are rejected before a run starts.
	Parameters []FnParameter
}

// FnParameter describes one key of an operation's "params".
//
// Type is a JSON schema type ("string", "number", "integer", "boolean",
// "array", "object"), several of them separated by commas ("number,array"),
// or "any". An empty Type means "string". Strings are always accepted as
// well, so every parameter can take a ${...} variable.
type FnParameter struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description" yaml:"description"`
	Mandatory   bool     `json:"mandatory" yaml:"mandatory"`
	Type        string   `json:"type" yaml:"type"`
	Enum        []string `json:"enum,omitempty" yaml:"enum,omitempty"`
}

type FnCategory string

const (
	FnCategoryFile       FnCategory = "File"
	FnCategoryImage      FnCategory = "Image"
	FnCategoryString     FnCategory = "String"
	FnCategoryTime       FnCategory = "Time"
	FnCategoryIO         FnCategory = "I/O"
	FnCategoryMessaging  FnCategory = "Messaging"
	FnCategoryOS         FnCategory = "OS"
	FnCategoryHTTP       FnCategory = "HTTP"
	FnCategoryHash       FnCategory = "Hash"
	FnCategoryMath       FnCategory = "Math"
	FnCategoryAI         FnCategory = "AI"
	FnCategoryUtils      FnCategory = "Utils"
	FnCategorySecrets    FnCategory = "Secrets"
	FnCategoryThirdParty FnCategory = "Third Party"
)

type fnHandler interface {
	init(fn *Fn)
}

// Fn is the registry of functions. It is safe for concurrent use.
type Fn struct {
	version string
	mutex   sync.RWMutex
	fns     map[string]*FnEntry
}

// GetFns returns a copy of all registered functions, keyed by action name.
func (f *Fn) GetFns() map[string]*FnEntry {
	f.mutex.RLock()
	defer f.mutex.RUnlock()
	return maps.Clone(f.fns)
}

// Get returns the function registered for an action name.
func (f *Fn) Get(name string) (*FnEntry, bool) {
	f.mutex.RLock()
	defer f.mutex.RUnlock()
	entry, ok := f.fns[name]
	return entry, ok
}

// Register adds a function under an action name, e.g. "crm.findCustomer".
// It fails if the name is empty or already taken, or if the entry does not
// set exactly one of Handler and EnvHandler.
func (f *Fn) Register(name string, entry *FnEntry) error {
	switch {
	case name == "":
		return errors.New("function name must not be empty")
	case entry == nil:
		return fmt.Errorf("function %q: entry must not be nil", name)
	case (entry.Handler == nil) == (entry.EnvHandler == nil):
		return fmt.Errorf("function %q: exactly one of Handler and EnvHandler must be set", name)
	}

	f.mutex.Lock()
	defer f.mutex.Unlock()
	if _, exists := f.fns[name]; exists {
		return fmt.Errorf("function already registered: %s", name)
	}
	f.fns[name] = entry
	return nil
}

// register adds a built-in function; a failure is a programming error.
func (f *Fn) register(name string, entry *FnEntry) {
	if err := f.Register(name, entry); err != nil {
		panic(err)
	}
}

func New(version string) *Fn {
	f := &Fn{version: version, fns: make(map[string]*FnEntry)}

	// setup fn handlers
	var h = []fnHandler{
		&fnHttp{category: FnCategoryHTTP},
		&fnAi{category: FnCategoryAI},
		&fnFile{category: FnCategoryFile},
		&fnS3{category: FnCategoryFile},
		&fnImage{category: FnCategoryImage},
		&fnHash{category: FnCategoryHash},
		&fnIo{category: FnCategoryIO},
		&fnMath{category: FnCategoryMath},
		&fnMessage{category: FnCategoryMessaging},
		&fnOs{category: FnCategoryOS},
		&fnTime{category: FnCategoryTime},
		&fnString{category: FnCategoryString},
		&fnCompare{category: FnCategoryUtils},
		&fnSecret{category: FnCategorySecrets},
		&fnThirdParty{category: FnCategoryThirdParty},
	}
	for _, handler := range h {
		handler.init(f)
	}

	return f
}
