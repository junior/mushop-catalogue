package web

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Metrics counts the requests and writes the numbers in the text format of
// Prometheus. The names are those of mushop-api, so one dashboard can show all
// parts of the shop. No label is taken from a request, so nobody can make the
// list grow.
type Metrics struct {
	connections func() (used, idle int)

	mu       sync.Mutex
	requests map[string]int       // by labels
	times    map[string]*duration // by labels
}

type duration struct {
	buckets [len(limits)]int
	count   int
	sum     float64
}

// limits are the upper ends of the buckets, in seconds.
var limits = [...]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// NewMetrics returns empty counters. The function tells how many connections to
// the database are at work, and how many are not.
func NewMetrics(connections func() (used, idle int)) *Metrics {
	return &Metrics{connections: connections, requests: map[string]int{}, times: map[string]*duration{}}
}

func (m *Metrics) count(route, method string, status int, took time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	labels := fmt.Sprintf(`route=%q,method=%q`, route, method)
	m.requests[fmt.Sprintf(`%s,status="%d"`, labels, status)]++
	d := m.times[labels]
	if d == nil {
		d = &duration{}
		m.times[labels] = d
	}
	d.count++
	d.sum += took.Seconds()
	for i, limit := range limits {
		if took.Seconds() <= limit {
			d.buckets[i]++
		}
	}
}

// ServeHTTP answers a scrape.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	out := &bytes.Buffer{}
	about := func(name, kind, help string) {
		fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	m.write(out, about)

	used, idle := m.connections()
	about("mushop_database_connections", "gauge", "Connections to the database.")
	fmt.Fprintf(out, "mushop_database_connections{state=\"used\"} %d\nmushop_database_connections{state=\"idle\"} %d\n", used, idle)
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	about("go_goroutines", "gauge", "Goroutines that exist.")
	fmt.Fprintf(out, "go_goroutines %d\n", runtime.NumGoroutine())
	about("go_memstats_heap_inuse_bytes", "gauge", "Memory of the heap that is in use.")
	fmt.Fprintf(out, "go_memstats_heap_inuse_bytes %d\n", memory.HeapInuse)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Write(out.Bytes())
}

func (m *Metrics) write(out *bytes.Buffer, about func(name, kind, help string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	about("mushop_requests_total", "counter", "Requests by route, method and status.")
	for _, labels := range slices.Sorted(maps.Keys(m.requests)) {
		fmt.Fprintf(out, "mushop_requests_total{%s} %d\n", labels, m.requests[labels])
	}
	const name = "mushop_request_duration_seconds"
	about(name, "histogram", "How long requests took, by route.")
	for _, labels := range slices.Sorted(maps.Keys(m.times)) {
		d := m.times[labels]
		for i, limit := range limits {
			fmt.Fprintf(out, "%s_bucket{%s,le=\"%v\"} %d\n", name, labels, limit, d.buckets[i])
		}
		fmt.Fprintf(out, "%s_bucket{%s,le=\"+Inf\"} %d\n%s_sum{%s} %v\n%s_count{%s} %d\n", name, labels, d.count, name, labels, d.sum, name, labels, d.count)
	}
}
