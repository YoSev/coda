package coda

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

func (c *Coda) run(ctx context.Context) error {
	start := time.Now()
	defer func() {
		since := time.Since(start)
		c.updateStats(func(s *CodaStats) { s.CodaRuntimeTotalMs += float64(since.Milliseconds()) })
	}()

	startUid, err := c.findEntrypoint()
	if err != nil {
		return err
	}
	if err := c.validateLinks(); err != nil {
		return fmt.Errorf("failed to validate links: %s", err)
	}

	c.debug(fmt.Sprintf("found %d operations", len(c.Operations)))
	lastUid, err := c.runOperations(ctx, startUid)
	c.async.Wait() // async operations belong to the run: wait for them in any case
	if err != nil {
		if lastUid == "" {
			return err
		}
		return fmt.Errorf("failed to execute node '%s': %s", lastUid, err)
	}
	return nil
}

// maxSteps returns the configured step limit of a run.
func (c *Coda) maxSteps() int {
	if c.Coda != nil && c.Coda.MaxSteps > 0 {
		return c.Coda.MaxSteps
	}
	return DefaultMaxSteps
}

func (c *Coda) runOperations(ctx context.Context, uid string) (string, error) {
	maxSteps := c.maxSteps()
	for steps := 0; uid != ""; steps++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("run canceled before operation '%s': %w", uid, err)
		}
		if steps >= maxSteps {
			return "", fmt.Errorf("run stopped after %d operations before operation '%s': maxSteps exceeded, the workflow probably loops forever", maxSteps, uid)
		}

		op, ok := c.Operations[uid]
		if !ok {
			return uid, fmt.Errorf("operation with UID %s not found", uid)
		}

		err := c.executeOperation(ctx, uid, op)
		if err != nil {
			if op.OnFail == "" {
				return uid, err
			}
			uid = op.OnFail
		} else {
			if op.OnSuccess == "" {
				return uid, nil
			}
			uid = op.OnSuccess
		}
	}

	return uid, nil
}

// executeOperation runs a single operation and writes exactly one log entry
// for it. For async operations the entry is written once the operation has
// finished, so their failures show up in the logs as well.
func (c *Coda) executeOperation(ctx context.Context, uid string, op Operation) error {
	start := time.Now()

	action, ok := fns.Get(op.Action)
	if !ok {
		action = nil
	}
	l := c.newOpLog(uid, op, action)
	if !ok {
		err := fmt.Errorf("unknown action: %s", op.Action)
		c.finishOperation(l, start, 0, err)
		return err
	}
	if c.isBlacklisted(action.Category) {
		c.updateStats(func(s *CodaStats) { s.OperationsBlacklistedTotal++ })
		err := fmt.Errorf("category of operation '%s' is disabled (%s)", op.Action, action.Category)
		c.finishOperation(l, start, 0, err)
		return err
	}

	p, err := c.resolveVariables(op.Params)
	if err != nil {
		c.updateStats(func(s *CodaStats) { s.VariablesFailedTotal++ })
		err = fmt.Errorf("failed to resolve variables: %v", err)
		c.finishOperation(l, start, 0, err)
		return err
	}
	op.Params = p
	l.op.Params = p // names the call after its resolved params
	l.started()

	execAndLog := func() error {
		attempts, err := c.execAndStore(ctx, l, action, op)
		c.updateStats(func(s *CodaStats) {
			s.OperationsTotal++
			s.OperationsRuntimeTotalMs += float64(time.Since(start).Milliseconds())
		})
		c.finishOperation(l, start, attempts, err)
		return err
	}

	if op.Async {
		c.async.Add(1)
		go func() {
			defer c.async.Done()
			_ = execAndLog() // the outcome is logged; async failures do not fail the run
		}()
		return nil
	}
	return execAndLog()
}

// finishOperation counts and logs the outcome of an operation.
func (c *Coda) finishOperation(l *opLog, start time.Time, attempts int, err error) {
	c.updateStats(func(s *CodaStats) {
		if err != nil {
			s.OperationsFailedTotal++
		} else {
			s.OperationsSuccessfulTotal++
		}
	})
	l.finished(start, attempts, err)
}

// execAndStore calls the operation's function, retrying it as configured,
// and stores its result. It returns the number of attempts made.
func (c *Coda) execAndStore(ctx context.Context, l *opLog, action *fn.FnEntry, op Operation) (int, error) {
	info := &fn.CallInfo{}
	result, attempts, err := c.callWithRetry(fn.WithCallInfo(ctx, info), l, action, op)
	if err != nil {
		return attempts, err
	}

	// delay locking to make this routine non-blocking during the actual execution
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if len(result) == 0 {
		return attempts, nil
	}
	if op.Store != "" {
		if c.Store == nil {
			c.Store = make(map[string]json.RawMessage)
		}
		if err := writeResult(c.Store, op.Store, result); err != nil {
			return attempts, fmt.Errorf("failed to store nested value: %v", err)
		}
	}
	if op.Secret != "" {
		if c.Secrets == nil {
			c.Secrets = make(map[string]json.RawMessage)
		}
		if err := writeResult(c.Secrets, op.Secret, result); err != nil {
			return attempts, fmt.Errorf("failed to store nested secret: %v", err)
		}
		c.markSecret(op.Secret, info.Plaintext())
	}
	return attempts, nil
}

// markSecret records whether the secret just written at path is plaintext (not masked in the
// logs) or confidential; under mutex. A confidential one under a plaintext path makes that
// whole path confidential: masking too much is better than too little.
func (c *Coda) markSecret(path string, plaintext bool) {
	if c.Coda == nil {
		c.Coda = &CodaSettings{}
	}
	kept := c.Coda.PlaintextSecrets[:0:0]
	for _, p := range c.Coda.PlaintextSecrets {
		under := p == path || strings.HasPrefix(p, path+".") // replaced by the new value
		above := strings.HasPrefix(path, p+".")              // contains the new value
		if under || (above && !plaintext) {
			continue
		}
		kept = append(kept, p)
	}
	if plaintext && !fn.IsPlaintextPath(path, kept) {
		kept = append(kept, path)
	}
	c.Coda.PlaintextSecrets = kept
}

// writeResult writes value into target (the store or the secrets) under path: a key, or
// dot-separated keys of nested objects.
func writeResult(target map[string]json.RawMessage, path string, value json.RawMessage) error {
	if !strings.Contains(path, ".") {
		target[path] = value
		return nil
	}
	return storeNestedJSONValue(target, path, value)
}

// callWithRetry calls the function up to 1 + op.Retry.Max times, until it
// succeeds or the run is canceled.
func (c *Coda) callWithRetry(ctx context.Context, l *opLog, action *fn.FnEntry, op Operation) (json.RawMessage, int, error) {
	retries, delay, backoff := 0, time.Duration(0), 1.0
	if op.Retry != nil {
		retries = max(op.Retry.Max, 0)
		delay = time.Duration(max(op.Retry.Delay, 0)) * time.Millisecond
		if op.Retry.Backoff > 1 {
			backoff = op.Retry.Backoff
		}
	}

	for attempt := 1; ; attempt++ {
		if info := fn.CallInfoFrom(ctx); info != nil {
			info.Reset()
		}
		result, err := c.callWithTimeout(ctx, l, action, op)
		if err == nil || attempt > retries || ctx.Err() != nil {
			return result, attempt, err
		}

		c.updateStats(func(s *CodaStats) { s.OperationsRetriedTotal++ })
		l.retrying(attempt, retries+1, delay, err)
		if waitErr := sleepContext(ctx, delay); waitErr != nil {
			return nil, attempt, fmt.Errorf("%w (retry canceled: %v)", err, waitErr)
		}
		delay = time.Duration(float64(delay) * backoff)
	}
}

// callWithTimeout runs one attempt of the function. It returns as soon as
// the run is canceled or the operation's timeout expires, even if the
// function ignores its context; its eventual result and logs are then discarded.
func (c *Coda) callWithTimeout(ctx context.Context, l *opLog, action *fn.FnEntry, op Operation) (json.RawMessage, error) {
	var closed atomic.Bool
	defer closed.Store(true)
	ctx = fn.WithLogger(ctx, l.logger(&closed))
	c.mutex.RLock()
	if c.secrets != nil {
		ctx = fn.WithSecretStore(ctx, c.secrets)
	}
	c.mutex.RUnlock()
	if op.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(op.Timeout)*time.Millisecond)
		defer cancel()
	}

	type outcome struct {
		result json.RawMessage
		err    error
	}
	done := make(chan outcome, 1) // buffered: an abandoned handler must not block forever
	go func() {
		result, err := c.callHandler(ctx, action, op.Params)
		done <- outcome{result, err}
	}()

	select {
	case o := <-done:
		if o.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && op.Timeout > 0 {
			return nil, fmt.Errorf("timed out after %dms: %w", op.Timeout, o.err)
		}
		return o.result, o.err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && op.Timeout > 0 {
			return nil, fmt.Errorf("timed out after %dms", op.Timeout)
		}
		return nil, fmt.Errorf("canceled: %w", ctx.Err())
	}
}

// sleepContext waits for d or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// callHandler runs the function, handing a snapshot of store and secrets to
// functions that ask for it.
func (c *Coda) callHandler(ctx context.Context, action *fn.FnEntry, params json.RawMessage) (json.RawMessage, error) {
	if action.EnvHandler == nil {
		return action.Handler(ctx, params)
	}

	c.mutex.RLock()
	env := &fn.FnEnv{Store: maps.Clone(c.Store), Secrets: maps.Clone(c.Secrets), PlaintextSecrets: slices.Clone(c.plaintextSecrets())}
	c.mutex.RUnlock()

	return action.EnvHandler(ctx, env, params)
}

func storeNestedJSONValue(target map[string]json.RawMessage, path string, value json.RawMessage) error {
	parts := strings.Split(path, ".")
	rootKey := parts[0]

	// Create or update the nested structure
	var rootObj map[string]interface{}

	// If the root key exists, start with that data
	if existingData, exists := target[rootKey]; exists {
		if err := json.Unmarshal(existingData, &rootObj); err != nil {
			rootObj = make(map[string]interface{})
		}
	} else {
		rootObj = make(map[string]interface{})
	}

	// Navigate to the right location and set the value
	var valueObj interface{}
	if err := json.Unmarshal(value, &valueObj); err != nil {
		// If we can't unmarshal as object, use the raw value
		valueObj = string(value)
	}

	// Navigate and build the nested structure
	current := rootObj
	for i := 1; i < len(parts)-1; i++ {
		key := parts[i]

		// Check if this path exists
		if _, exists := current[key]; !exists {
			current[key] = make(map[string]interface{})
		}

		// If it's not a map, convert it
		if nextMap, ok := current[key].(map[string]interface{}); ok {
			current = nextMap
		} else {
			// Replace with a new map
			newMap := make(map[string]interface{})
			current[key] = newMap
			current = newMap
		}
	}

	// Set the final value
	if len(parts) > 1 {
		lastKey := parts[len(parts)-1]
		current[lastKey] = valueObj
	}

	// Convert back to JSON
	updatedData, err := json.Marshal(rootObj)
	if err != nil {
		return err
	}

	// Store the updated structure
	target[rootKey] = json.RawMessage(updatedData)
	return nil
}

func (c *Coda) isBlacklisted(category fn.FnCategory) bool {
	if len(c.blacklist) == 0 {
		return false
	}
	for _, bl := range c.blacklist {
		if bl == category {
			return true
		}
	}
	return false
}
