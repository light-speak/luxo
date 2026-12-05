package check

import "sync"

// Observation is diagnostic only: never attach it to a timed benchmark.
type Observation struct {
	mu                sync.Mutex
	sql               []string
	request, response int
	bodySet           bool
}

type Report struct {
	SQL           []string `json:"sql"`
	RequestBytes  int      `json:"requestBodyBytes"`
	ResponseBytes int      `json:"responseBodyBytes"`
}

func (o *Observation) Reset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sql = nil
	o.bodySet = false
}

func (o *Observation) Query(sql string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sql = append(o.sql, sql)
}

// Body overrides adapter JSON sizes with the actual protocol body sizes.
func (o *Observation) Body(request, response int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.request, o.response, o.bodySet = request, response, true
}

func (o *Observation) Snapshot(request, response int) Report {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bodySet {
		request, response = o.request, o.response
	}
	return Report{SQL: append([]string(nil), o.sql...), RequestBytes: request, ResponseBytes: response}
}
