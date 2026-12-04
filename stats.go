package coda

type CodaStats struct {
	CodaRuntimeTotalMs float64 `json:"coda_runtime_total_ms" yaml:"coda_runtime_total_ms"`

	OperationsRuntimeTotalMs   float64 `json:"operations_runtime_total_ms" yaml:"operations_runtime_total_ms"`
	OperationsTotal            float64 `json:"operations_total" yaml:"operations_total"`
	OperationsSuccessfulTotal  float64 `json:"operations_successful_total" yaml:"operations_successful_total"`
	OperationsFailedTotal      float64 `json:"operations_failed_total" yaml:"operations_failed_total"`
	OperationsBlacklistedTotal float64 `json:"operations_blacklisted_total" yaml:"operations_blacklisted_total"`
	OperationsRetriedTotal     float64 `json:"operations_retried_total" yaml:"operations_retried_total"`

	VariablesTotal           float64 `json:"variables_total" yaml:"variables_total"`
	VariablesFailedTotal     float64 `json:"variables_failed_total" yaml:"variables_failed_total"`
	VariablesSuccessfulTotal float64 `json:"variables_successful_total" yaml:"variables_successful_total"`
}

func (c *Coda) newStats() *CodaStats {
	return &CodaStats{}
}

// updateStats changes the stats; async operations update them concurrently.
func (c *Coda) updateStats(update func(s *CodaStats)) {
	c.statsMutex.Lock()
	defer c.statsMutex.Unlock()
	update(c.Stats)
}

// statsSnapshot returns a copy of the stats.
func (c *Coda) statsSnapshot() *CodaStats {
	c.statsMutex.Lock()
	defer c.statsMutex.Unlock()
	s := *c.Stats
	return &s
}
