package obs

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The gateway's metrics, in the Prometheus text format (version 0.0.4) on
// GET /metrics. Written by hand rather than with client_golang: a handful of
// counters and histograms do not justify the dependency tree. Label values
// are bounded by construction (decision codes, stage names, route patterns,
// SQLSTATE classes): never a tenant, agent or user id.
var (
	// ToolCalls counts every governed tool call by its decision and the stage
	// that decided it (pipeline.Run).
	ToolCalls = newCounter("conduit_tool_calls_total",
		"Governed tool calls by decision code and deciding stage.", "decision", "stage")
	// StageSeconds is how long each pipeline stage took, audit included.
	StageSeconds = newHistogram("conduit_pipeline_stage_seconds",
		"Time spent in each pipeline stage.", latencyBuckets, "stage")
	// CallSeconds is a tool call's time through the pipeline, end to end.
	CallSeconds = newHistogram("conduit_tool_call_seconds",
		"Time a governed tool call spent in the pipeline, audit excluded.", latencyBuckets)
	// HTTPRequests and HTTPSeconds are per route pattern ("GET /v1/agents/{id}").
	HTTPRequests = newCounter("conduit_http_requests_total",
		"HTTP requests by route pattern and status code.", "route", "code")
	HTTPSeconds = newHistogram("conduit_http_request_seconds",
		"HTTP request duration by route pattern.", latencyBuckets, "route")
	// DependencyErrors counts failed calls to Postgres (kind: the SQLSTATE
	// class, "timeout", "canceled" or "connection") and Redis.
	DependencyErrors = newCounter("conduit_dependency_errors_total",
		"Errors from Postgres and Redis by dependency and kind.", "dependency", "kind")
	// Panics counts recovered panics: "http" (a handler) or "pipeline" (a stage).
	Panics = newCounter("conduit_panics_total", "Recovered panics by where they happened.", "where")
	// SearchDegraded counts searches that ran keyword-only because the query
	// could not be embedded (embedder down, slow or refused; ADR-009).
	SearchDegraded = newCounter("conduit_search_degraded_total",
		"Searches that ran without their vector channel because the query could not be embedded.")
	// UpstreamCalls and UpstreamSyncs are calls to and listings of workspaces'
	// MCP servers: "ok", "tool_error", or the code (UPSTREAM_TIMEOUT, ...).
	UpstreamCalls = newCounter("conduit_upstream_calls_total", "Tool calls sent to MCP servers by outcome.", "outcome")
	UpstreamSyncs = newCounter("conduit_upstream_sync_total", "Tool listings read from MCP servers by outcome.", "outcome")
	// UpstreamCircuitOpened counts servers left alone for a while after
	// failing to connect several times in a row.
	UpstreamCircuitOpened = newCounter("conduit_upstream_circuit_opened_total", "Times an MCP server stopped being tried for a while.")
	// UpstreamSeconds is how long an MCP server took to answer a call.
	UpstreamSeconds = newHistogram("conduit_upstream_call_seconds",
		"Time spent waiting for MCP servers.", latencyBuckets)
)

// From 0.5 ms (a Redis round trip) to 10 s (past every timeout).
var latencyBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type metric interface {
	write(w *bufio.Writer)
}

var (
	registryMu sync.Mutex
	registry   []metric
)

func register(m metric) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = append(registry, m)
}

// WriteMetrics writes every metric in the text format.
func WriteMetrics(out io.Writer) error {
	registryMu.Lock()
	ms := slices.Clone(registry)
	registryMu.Unlock()
	w := bufio.NewWriter(out)
	for _, m := range ms {
		m.write(w)
	}
	return w.Flush()
}

// MetricsHandler serves WriteMetrics.
func MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = WriteMetrics(w)
	})
}

// series is one label combination.
type series struct {
	labels []string
	value  float64  // counter
	counts []uint64 // histogram: per bucket, not cumulative
	sum    float64  // histogram
	count  uint64   // histogram
}

type vec struct {
	name, help, kind string
	labels           []string
	buckets          []float64
	mu               sync.Mutex
	series           map[string]*series
}

func (v *vec) get(values []string) *series {
	if len(values) != len(v.labels) {
		// A programming error; drop the sample rather than panic in a request.
		return nil
	}
	key := strings.Join(values, "\xff")
	s, ok := v.series[key]
	if !ok {
		s = &series{labels: slices.Clone(values)}
		if v.buckets != nil {
			s.counts = make([]uint64, len(v.buckets))
		}
		v.series[key] = s
	}
	return s
}

func (v *vec) write(w *bufio.Writer) {
	v.mu.Lock()
	defer v.mu.Unlock()
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", v.name, v.help, v.name, v.kind)
	keys := make([]string, 0, len(v.series))
	for k := range v.series {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		s := v.series[k]
		if v.kind == "counter" {
			fmt.Fprintf(w, "%s%s %s\n", v.name, labelSet(v.labels, s.labels, "", ""), formatFloat(s.value))
			continue
		}
		var cum uint64
		for i, b := range v.buckets {
			cum += s.counts[i]
			fmt.Fprintf(w, "%s_bucket%s %d\n", v.name, labelSet(v.labels, s.labels, "le", formatFloat(b)), cum)
		}
		fmt.Fprintf(w, "%s_bucket%s %d\n", v.name, labelSet(v.labels, s.labels, "le", "+Inf"), s.count)
		fmt.Fprintf(w, "%s_sum%s %s\n", v.name, labelSet(v.labels, s.labels, "", ""), formatFloat(s.sum))
		fmt.Fprintf(w, "%s_count%s %d\n", v.name, labelSet(v.labels, s.labels, "", ""), s.count)
	}
}

func labelSet(names, values []string, extraName, extraValue string) string {
	if len(names) == 0 && extraName == "" {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(n)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(values[i]))
		b.WriteByte('"')
	}
	if extraName != "" {
		if len(names) > 0 {
			b.WriteByte(',')
		}
		b.WriteString(extraName)
		b.WriteString(`="`)
		b.WriteString(extraValue)
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapeLabel(v string) string { return labelEscaper.Replace(v) }

func formatFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// Counter is a counter with labels.
type Counter struct{ v *vec }

func newCounter(name, help string, labels ...string) *Counter {
	c := &Counter{v: &vec{name: name, help: help, kind: "counter", labels: labels, series: map[string]*series{}}}
	register(c.v)
	return c
}

// Inc adds one to the series with these label values, in label order.
func (c *Counter) Inc(values ...string) { c.Add(1, values...) }

func (c *Counter) Add(n float64, values ...string) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	if s := c.v.get(values); s != nil {
		s.value += n
	}
}

// Value reads one series (tests).
func (c *Counter) Value(values ...string) float64 {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	if s, ok := c.v.series[strings.Join(values, "\xff")]; ok {
		return s.value
	}
	return 0
}

// Histogram is a histogram with labels.
type Histogram struct{ v *vec }

func newHistogram(name, help string, buckets []float64, labels ...string) *Histogram {
	h := &Histogram{v: &vec{name: name, help: help, kind: "histogram", labels: labels, buckets: buckets, series: map[string]*series{}}}
	register(h.v)
	return h
}

// Observe records one value (seconds, for the latency histograms).
func (h *Histogram) Observe(x float64, values ...string) {
	h.v.mu.Lock()
	defer h.v.mu.Unlock()
	s := h.v.get(values)
	if s == nil {
		return
	}
	if i, _ := slices.BinarySearch(h.v.buckets, x); i < len(h.v.buckets) {
		s.counts[i]++
	}
	s.sum += x
	s.count++
}

// Count reads one series' number of observations (tests).
func (h *Histogram) Count(values ...string) uint64 {
	h.v.mu.Lock()
	defer h.v.mu.Unlock()
	if s, ok := h.v.series[strings.Join(values, "\xff")]; ok {
		return s.count
	}
	return 0
}
