package coda

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/yosev/coda/pkg/fn"
	"sigs.k8s.io/yaml"

	_ "embed"
)

//go:embed .version
var VERSION string

var fns = fn.New(VERSION)

// CodaSettings contains the settings for the coda engine
type CodaSettings struct {
	// Return logs of the coda run
	Logs bool `json:"logs" yaml:"logs"` // optional

	// Return runtime stats of the coda run
	Stats bool `json:"stats" yaml:"stats"` // optional

	// Return the coda settings and operations
	Extended bool `json:"extended" yaml:"extended"` // optional

	// Maximum number of operations a run may execute (default 10000). Stops
	// workflows that loop forever through their onSuccess / onFail links.
	MaxSteps int `json:"maxSteps,omitempty" yaml:"maxSteps,omitempty"` // optional

	// Least important level of the log entries written: debug, info (default), warn or
	// error. debug adds an entry when an operation starts and the details functions log.
	LogLevel LogLevel `json:"logLevel,omitempty" yaml:"logLevel,omitempty"` // optional

	// Secrets that are not confidential: paths like "region" or "coda.region" whose values
	// (and everything under them) are not masked in the logs. All other secrets are. Kept
	// up to date while the run writes secrets (the operation's "secret" field).
	PlaintextSecrets []string `json:"plaintextSecrets,omitempty" yaml:"plaintextSecrets,omitempty"` // optional
}

// DefaultMaxSteps applies when CodaSettings.MaxSteps is not set.
const DefaultMaxSteps = 10000

// Retry makes an operation try its function again when it fails.
type Retry struct {
	// Number of retries after the first attempt.
	Max int `json:"max" yaml:"max"`
	// Milliseconds to wait before the first retry.
	Delay int `json:"delay,omitempty" yaml:"delay,omitempty"`
	// Factor the delay is multiplied with after every retry (default 1: constant delay).
	Backoff float64 `json:"backoff,omitempty" yaml:"backoff,omitempty"`
}

// Operation is a single operation to be executed
type Operation struct {
	Entrypoint bool            `json:"entrypoint,omitempty" yaml:"entrypoint,omitempty"` // optional
	Action     string          `json:"action" yaml:"action"`                             // mandatory
	Params     json.RawMessage `json:"params,omitempty" yaml:"params,omitempty"`         // optional
	Store      string          `json:"store,omitempty" yaml:"store,omitempty"`           // optional
	// Secret puts the result into the secrets instead of (or besides) the store, like Store:
	// readable as ${secrets.<path>}, but never part of the output and masked in the logs.
	Secret    string `json:"secret,omitempty" yaml:"secret,omitempty"`       // optional
	OnSuccess string `json:"onSuccess,omitempty" yaml:"onSuccess,omitempty"` // optional
	OnFail    string `json:"onFail,omitempty" yaml:"onFail,omitempty"`       // optional
	Async     bool   `json:"async,omitempty" yaml:"async,omitempty"`         // optional
	Timeout   int    `json:"timeout,omitempty" yaml:"timeout,omitempty"`     // optional, milliseconds per attempt
	Retry     *Retry `json:"retry,omitempty" yaml:"retry,omitempty"`         // optional
}

type source string

const (
	SOURCE_JSON source = "json" // source is JSON input
	SOURCE_YAML source = "yaml" // source is YAML input
)

// Coda is the main struct for the coda engine
type Coda struct {
	Coda       *CodaSettings              `json:"coda,omitempty" yaml:"coda,omitempty"`   // optional
	Logs       []LogEntry                 `json:"logs,omitempty" yaml:"logs,omitempty"`   // optional
	Stats      *CodaStats                 `json:"stats,omitempty" yaml:"stats,omitempty"` // optional
	Store      map[string]json.RawMessage `json:"store" yaml:"store"`
	Secrets    map[string]json.RawMessage `json:"secrets" yaml:"secrets"`
	Operations map[string]Operation       `json:"operations,omitempty" yaml:"operations,omitempty"` // mandatory

	Fn         *fn.Fn `json:"-" yaml:"-"`
	source     source
	mutex      sync.RWMutex
	logMutex   sync.Mutex
	emitMutex  sync.Mutex     // held while an entry is added and handed to onLog, to keep their order
	onLog      func(LogEntry) // see OnLog
	executions map[string]int // executions per operation so far, under logMutex
	statsMutex sync.Mutex
	async      sync.WaitGroup // async operations still running
	blacklist  []fn.FnCategory
	secrets    fn.SecretStore // see SetSecretStore
}

type codaDTO struct {
	Coda       *CodaSettings              `json:"coda,omitempty" yaml:"coda,omitempty"`
	Logs       []LogEntry                 `json:"logs,omitempty" yaml:"logs,omitempty"`
	Stats      *CodaStats                 `json:"stats,omitempty" yaml:"stats,omitempty"`
	Store      map[string]json.RawMessage `json:"store" yaml:"store"`
	Operations map[string]Operation       `json:"operations,omitempty" yaml:"operations,omitempty"`
}

// New creates a new Coda instance with default settings
func New() *Coda {
	return new()
}

// Register adds a custom function that workflows can call as an
// operation's "action". Register functions at program start, before
// workflows are loaded: the JSON schema used to validate workflows is
// regenerated to include them. See fn.FnEntry for how to describe a function.
//
// The registry is shared by all Coda instances.
func Register(name string, entry *fn.FnEntry) error {
	if err := fns.Register(name, entry); err != nil {
		return err
	}
	resetSchema()
	return nil
}

// Run executes the coda operations and returns any error encountered.
// It returns once all operations, async ones included, have finished.
func (c *Coda) Run() error {
	return c.run(context.Background())
}

// RunContext is Run with a context: canceling ctx stops the run and the
// operations still running.
func (c *Coda) RunContext(ctx context.Context) error {
	return c.run(ctx)
}

func (c *Coda) ToDto() *codaDTO {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	var out = &codaDTO{Store: c.Store}

	if c.Coda != nil {
		if c.Coda.Logs {
			out.Logs = c.logs()
		}
		if c.Coda.Stats {
			out.Stats = c.statsSnapshot()
		}
		if c.Coda.Extended {
			out.Coda = c.Coda
			out.Operations = c.Operations
		}
	}

	return out
}

// Marshal the Coda instance to json or yaml based on the source
func (c *Coda) Marshal() ([]byte, error) {
	if c.source == SOURCE_YAML {
		// If the source is YAML, marshal to YAML
		return yaml.Marshal(c.ToDto())
	}
	return json.Marshal(c.ToDto())
}

// SetSecretStore sets where the functions secret.get, secret.set and secret.delete keep
// their values beyond the run, e.g. a server shared by the runs of several workflows.
// Without one, these functions fail. Set it before Run.
func (c *Coda) SetSecretStore(store fn.SecretStore) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.secrets = store
}

// Blacklist categories of operations for this run
func (c *Coda) Blacklist(category fn.FnCategory) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.blacklist = append(c.blacklist, category)
}

// Create a new Coda instance from a JSON string
func (c *Coda) FromJson(j string) (*Coda, error) {
	err := c.validateSchema(j)
	if err != nil {
		return nil, err
	}

	c.source = SOURCE_JSON // set source to JSON
	err = json.Unmarshal([]byte(j), c)
	if err != nil {
		return nil, err
	}

	c.debug("initialized new coda instance from json")
	return c, nil
}

// Create a new Coda instance from a YAML string
func (c *Coda) FromYaml(y string) (*Coda, error) {
	if strings.HasPrefix(y, "{") || strings.HasPrefix(y, "[") {
		return nil, fmt.Errorf("input is not a valid YAML string")
	}

	j, err := yaml.YAMLToJSON([]byte(y))
	if err != nil {
		return nil, err
	}
	if err := c.validateSchema(string(j)); err != nil {
		return nil, err
	}

	c.source = SOURCE_YAML // set source to YAML
	if err := json.Unmarshal(j, c); err != nil {
		return nil, err
	}

	c.debug("initialized new coda instance from yaml")
	return c, nil
}

// new creates a new Coda instance with default settings
func new() *Coda {
	c := &Coda{
		Coda: &CodaSettings{
			Logs:     false,
			Stats:    false,
			Extended: false,
		},
		Logs:       []LogEntry{},
		Store:      make(map[string]json.RawMessage),
		Operations: make(map[string]Operation),
		executions: make(map[string]int),

		Fn:        fns,
		blacklist: []fn.FnCategory{},
		mutex:     sync.RWMutex{},
	}
	c.Stats = c.newStats()
	return c
}
