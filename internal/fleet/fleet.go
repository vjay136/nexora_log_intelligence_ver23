// Package fleet manages the registry of all nli-agent client nodes.
package fleet

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"nexora.local/nli-v20/internal/protocol"
)

// NodeStatus constants.
const (
	StatusOnline   = "online"
	StatusOffline  = "offline"
	StatusDegraded = "degraded" // parsing errors > threshold
)

// Node represents a registered nli-agent installation on a Linux host.
type Node struct {
	ID                  string            `json:"id"`
	Hostname            string            `json:"hostname"`
	IP                  string            `json:"ip"`
	OS                  string            `json:"os"`
	Arch                string            `json:"arch"`
	Version             string            `json:"version"`
	ReleaseID           string            `json:"release_id,omitempty"`
	FeatureCapabilities []string          `json:"feature_capabilities,omitempty"`
	ConfigHash          string            `json:"config_hash"`
	MetricsURL          string            `json:"metrics_url"`
	ControlURL          string            `json:"control_url"`
	Tags                map[string]string `json:"tags"`
	LastSeen            time.Time         `json:"last_seen"`
	RegisteredAt        time.Time         `json:"registered_at"`
	Status              string            `json:"status"`
	Metrics             *NodeMetrics      `json:"metrics,omitempty"`
	Issues              []string          `json:"issues,omitempty"`
	Parsers             []ParserStatus    `json:"parsers,omitempty"`
	ActiveRollout       string            `json:"active_rollout,omitempty"`
	TokenHash           string            `json:"token_hash,omitempty"`
}

type ParserStatus struct {
	ID          string `json:"id"`
	Version     int    `json:"version"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"`
	TestStatus  string `json:"test_status,omitempty"`
}

// NodeMetrics holds the latest counters from a node.
type NodeMetrics struct {
	LokiDelivery                *protocol.DeliveryMetrics `json:"loki_delivery,omitempty"`
	ClickHouseDelivery          *protocol.DeliveryMetrics `json:"clickhouse_delivery,omitempty"`
	Filtered                    uint64                    `json:"logs_filtered,omitempty"`
	InputPolicyErrors           uint64                    `json:"input_policy_errors,omitempty"`
	OutputFieldsRemoved         uint64                    `json:"output_fields_removed,omitempty"`
	Received                    uint64                    `json:"logs_received"`
	Parsed                      uint64                    `json:"logs_parsed"`
	Quarantined                 uint64                    `json:"logs_quarantined"`
	Errors                      uint64                    `json:"errors"`
	ParseRate                   float64                   `json:"parse_rate_pct"` // parsed/received * 100
	ParseLatencyMs              float64                   `json:"parse_latency_ms,omitempty"`
	CPUPercent                  float64                   `json:"cpu_percent,omitempty"`
	MemoryBytes                 uint64                    `json:"memory_bytes,omitempty"`
	MemoryPercent               float64                   `json:"memory_percent,omitempty"`
	Load1                       float64                   `json:"load_1m,omitempty"`
	Load5                       float64                   `json:"load_5m,omitempty"`
	Load15                      float64                   `json:"load_15m,omitempty"`
	HostMetricsAvailable        bool                      `json:"host_metrics_available"`
	UPESMetricsAvailable        bool                      `json:"upes_metrics_available"`
	UPESUniqueFailureSignatures uint64                    `json:"upes_unique_failure_signatures,omitempty"`
	UPESObservedFailures        uint64                    `json:"upes_observed_failures,omitempty"`
	UPESDiscoveryQueued         uint64                    `json:"upes_discovery_queued,omitempty"`
	UPESDiscoveryDropped        uint64                    `json:"upes_discovery_dropped,omitempty"`
	UPESDiscoveryPending        uint64                    `json:"upes_discovery_pending,omitempty"`
	UpdatedAt                   time.Time                 `json:"updated_at"`
}

// Fleet is the node registry.
type Fleet struct {
	mu    sync.RWMutex
	nodes map[string]*Node
	path  string

	// Separate from mu so arriving reports can queue during disk I/O.
	heartbeatMu         sync.Mutex
	pending             []*heartbeatWrite
	flushing            bool
	nextHeartbeatCommit time.Time // accessed only by the active flush worker
}

// New creates a Fleet, loading persisted state from path.
func New(path string) *Fleet {
	f := &Fleet{nodes: make(map[string]*Node), path: path}
	f.load()
	return f
}

func (f *Fleet) load() {
	data, err := os.ReadFile(f.path)
	if err != nil {
		return
	}
	var nodes []*Node
	if err := json.Unmarshal(data, &nodes); err != nil {
		return
	}
	for _, n := range nodes {
		f.nodes[n.ID] = n
	}
}

func (f *Fleet) save() error {
	nodes := make([]*Node, 0, len(f.nodes))
	for _, n := range f.nodes {
		nodes = append(nodes, n)
	}
	data, err := json.Marshal(nodes)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

// RegisterEnrollment atomically persists registration and its credential.
// Retrying a bound enrollment preserves fleet metadata and refreshes the token.
func (f *Fleet) RegisterEnrollment(n Node, token string) error {
	if err := ValidateFeatureCapabilities(n.ReleaseID, n.FeatureCapabilities); err != nil {
		return err
	}
	reportedRelease := n.ReleaseID
	reportedCapabilities := append([]string(nil), n.FeatureCapabilities...)
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, registered := f.nodes[n.ID]
	if registered {
		n = *existing
	} else {
		n.RegisteredAt = time.Now().UTC()
	}
	// Preserve operator labels on a bound enrollment retry, while recording
	// the current parsing-engine capabilities with the credential atomically.
	n.ReleaseID, n.FeatureCapabilities = reportedRelease, reportedCapabilities
	n.LastSeen = time.Now().UTC()
	n.Status = StatusOnline
	digest := sha256.Sum256([]byte(token))
	n.TokenHash = hex.EncodeToString(digest[:])
	f.nodes[n.ID] = &n
	if err := f.save(); err != nil {
		if registered {
			f.nodes[n.ID] = existing
		} else {
			delete(f.nodes, n.ID)
		}
		return err
	}
	return nil
}

// Register adds or updates a node. Called when a client checks in.
func (f *Fleet) Register(n *Node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n.LastSeen = time.Now().UTC()
	if existing, ok := f.nodes[n.ID]; ok {
		n.RegisteredAt = existing.RegisteredAt
		if n.TokenHash == "" {
			n.TokenHash = existing.TokenHash
		}
	} else {
		n.RegisteredAt = time.Now().UTC()
	}
	n.Status = StatusOnline
	f.nodes[n.ID] = n
	f.save()
}

// Heartbeat updates last_seen and metrics for a node.
func (f *Fleet) Heartbeat(nodeID string, m *NodeMetrics) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node not found: %s", nodeID)
	}
	n.LastSeen = time.Now().UTC()
	n.Status = StatusOnline
	if m != nil {
		m.UpdatedAt = time.Now().UTC()
		if m.Received > 0 {
			m.ParseRate = float64(m.Parsed) / float64(m.Received) * 100
		}
		n.Metrics = m
		if m.Errors > 100 {
			n.Status = StatusDegraded
		}
	}
	f.save()
	return nil
}

// MarkStale marks nodes that haven't checked in within timeout as offline.
func (f *Fleet) MarkStale(timeout time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	changed := false
	for _, n := range f.nodes {
		if n.Status == StatusOnline && time.Since(n.LastSeen) > timeout {
			n.Status = StatusOffline
			changed = true
		}
	}
	if changed {
		f.save()
	}
}

// All returns a snapshot of all nodes.
func (f *Fleet) All() []*Node {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]*Node, 0, len(f.nodes))
	for _, n := range f.nodes {
		cp := *n
		cp.TokenHash = ""
		cp.Tags = cloneTags(n.Tags)
		cp.FeatureCapabilities = append([]string(nil), n.FeatureCapabilities...)
		cp.Issues = append([]string(nil), n.Issues...)
		cp.Parsers = append([]ParserStatus(nil), n.Parsers...)
		out = append(out, &cp)
	}
	return out
}

// Get returns a node by ID.
func (f *Fleet) Get(id string) (*Node, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	n, ok := f.nodes[id]
	if !ok {
		return nil, false
	}
	cp := *n
	cp.TokenHash = ""
	cp.Tags = cloneTags(n.Tags)
	cp.FeatureCapabilities = append([]string(nil), n.FeatureCapabilities...)
	cp.Issues = append([]string(nil), n.Issues...)
	cp.Parsers = append([]ParserStatus(nil), n.Parsers...)
	return &cp, true
}

// Stats returns fleet-wide aggregate statistics.
func (f *Fleet) Stats() map[string]interface{} {
	f.mu.RLock()
	defer f.mu.RUnlock()
	total, online, offline, degraded := 0, 0, 0, 0
	var totalReceived, totalParsed uint64
	for _, n := range f.nodes {
		total++
		switch n.Status {
		case StatusOnline:
			online++
		case StatusOffline:
			offline++
		case StatusDegraded:
			degraded++
		}
		if n.Metrics != nil {
			totalReceived += n.Metrics.Received
			totalParsed += n.Metrics.Parsed
		}
	}
	parseRate := 0.0
	if totalReceived > 0 {
		parseRate = float64(totalParsed) / float64(totalReceived) * 100
	}
	return map[string]interface{}{
		"total": total, "online": online, "offline": offline, "degraded": degraded,
		"total_logs_received": totalReceived,
		"total_logs_parsed":   totalParsed,
		"fleet_parse_rate":    parseRate,
	}
}

// SetToken stores only a SHA-256 digest of a node credential.
func (f *Fleet) SetToken(nodeID, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node not found: %s", nodeID)
	}
	digest := sha256.Sum256([]byte(token))
	node.TokenHash = hex.EncodeToString(digest[:])
	f.save()
	return nil
}

// Authorize verifies a node credential without exposing stored digests.
func (f *Fleet) Authorize(nodeID, token string) bool {
	if token == "" {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	candidate := hex.EncodeToString(digest[:])
	f.mu.RLock()
	defer f.mu.RUnlock()
	node, ok := f.nodes[nodeID]
	return ok && node.TokenHash != "" && subtle.ConstantTimeCompare([]byte(node.TokenHash), []byte(candidate)) == 1
}

// UpdateHeartbeat records runtime state and parser inventory from an agent.
func (f *Fleet) UpdateHeartbeat(nodeID, version, configHash, health string, issues []string, parsers []ParserStatus, metrics *NodeMetrics) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node not found: %s", nodeID)
	}
	applyHeartbeat(node, version, configHash, health, issues, parsers, metrics)
	f.save()
	return nil
}

func applyHeartbeat(node *Node, version, configHash, health string, issues []string, parsers []ParserStatus, metrics *NodeMetrics) {
	node.LastSeen = time.Now().UTC()
	node.Version = version
	node.ConfigHash = configHash
	node.Issues = append([]string(nil), issues...)
	node.Parsers = append([]ParserStatus(nil), parsers...)
	node.Status = StatusOnline
	if health == StatusDegraded || len(issues) > 0 {
		node.Status = StatusDegraded
	}
	if metrics != nil {
		metrics.UpdatedAt = time.Now().UTC()
		if metrics.Received > 0 {
			metrics.ParseRate = float64(metrics.Parsed) / float64(metrics.Received) * 100
		}
		node.Metrics = metrics
		if metrics.Errors > 100 {
			node.Status = StatusDegraded
		}
	}
}

func cloneTags(tags map[string]string) map[string]string {
	if tags == nil {
		return nil
	}
	copyOfTags := make(map[string]string, len(tags))
	for key, value := range tags {
		copyOfTags[key] = value
	}
	return copyOfTags
}

// ValidateFeatureCapabilities bounds additive metadata before mutating fleet state.
func ValidateFeatureCapabilities(release string, capabilities []string) error {
	if len(release) > 128 || len(capabilities) > 32 {
		return fmt.Errorf("node capabilities exceed bounds")
	}
	valid := func(value string) bool {
		for _, c := range value {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' || c == '+') {
				return false
			}
		}
		return true
	}
	if !valid(release) {
		return fmt.Errorf("invalid release identity")
	}
	for _, capability := range capabilities {
		if len(capability) == 0 || len(capability) > 64 || !valid(capability) {
			return fmt.Errorf("invalid node capability")
		}
	}
	return nil
}

// UpdateFeatureCapabilities persists only an authenticated node's bounded advertised capabilities.
func (f *Fleet) UpdateFeatureCapabilities(id, release string, capabilities []string) error {
	if err := ValidateFeatureCapabilities(release, capabilities); err != nil {
		return err
	}
	values := uniqueCapabilities(capabilities)
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.nodes[id]
	if !ok {
		return fmt.Errorf("node not found: %s", id)
	}
	oldRelease, oldCapabilities := node.ReleaseID, node.FeatureCapabilities
	node.ReleaseID = release
	node.FeatureCapabilities = values
	if err := f.save(); err != nil {
		node.ReleaseID = oldRelease
		node.FeatureCapabilities = oldCapabilities
		return err
	}
	return nil
}

func uniqueCapabilities(capabilities []string) []string {
	seen := map[string]bool{}
	values := make([]string, 0, len(capabilities))
	for _, capability := range capabilities {
		if !seen[capability] {
			seen[capability] = true
			values = append(values, capability)
		}
	}
	return values
}

var ErrUnknownNode = errors.New("node not found")

// HeartbeatReport holds runtime and capability state from the same request.
type HeartbeatReport struct {
	NodeID, Version, ConfigHash, Health, ReleaseID string
	Issues, FeatureCapabilities                    []string
	Parsers                                        []ParserStatus
	Metrics                                        *NodeMetrics
}

type heartbeatWrite struct {
	report HeartbeatReport
	done   chan error
}

const maxQueuedHeartbeats = 1024

var ErrHeartbeatQueueFull = errors.New("heartbeat queue full")

// RecordHeartbeat commits the report before acknowledging it. Large fleets
// coalesce reports between consecutive snapshots to bound steady write load.
func (f *Fleet) RecordHeartbeat(report HeartbeatReport) error {
	if err := ValidateFeatureCapabilities(report.ReleaseID, report.FeatureCapabilities); err != nil {
		return err
	}
	report.FeatureCapabilities = uniqueCapabilities(report.FeatureCapabilities)
	write := &heartbeatWrite{report: report, done: make(chan error, 1)}
	f.heartbeatMu.Lock()
	if len(f.pending) >= maxQueuedHeartbeats {
		f.heartbeatMu.Unlock()
		return ErrHeartbeatQueueFull
	}
	f.pending = append(f.pending, write)
	if !f.flushing {
		f.flushing = true
		go f.flushHeartbeats()
	}
	f.heartbeatMu.Unlock()
	return <-write.done
}

func (f *Fleet) flushHeartbeats() {
	for {
		f.heartbeatMu.Lock()
		if len(f.pending) == 0 {
			f.flushing = false
			f.heartbeatMu.Unlock()
			return
		}
		if delay := time.Until(f.nextHeartbeatCommit); delay > 0 {
			f.heartbeatMu.Unlock()
			time.Sleep(delay)
			continue
		}
		batch := f.pending
		f.pending = nil
		f.heartbeatMu.Unlock()
		f.commitHeartbeats(batch)
	}
}

func (f *Fleet) commitHeartbeats(batch []*heartbeatWrite) {
	f.mu.Lock()
	defer f.mu.Unlock()
	originals := make(map[string]*Node)
	accepted := batch[:0]
	for _, write := range batch {
		r := write.report
		node := f.nodes[r.NodeID]
		if node == nil {
			write.done <- fmt.Errorf("%w: %s", ErrUnknownNode, r.NodeID)
			continue
		}
		if _, copied := originals[r.NodeID]; !copied {
			originals[r.NodeID] = node
			next := *node
			node = &next
			f.nodes[r.NodeID] = node
		}
		applyHeartbeat(node, r.Version, r.ConfigHash, r.Health, r.Issues, r.Parsers, r.Metrics)
		node.ReleaseID = r.ReleaseID
		node.FeatureCapabilities = r.FeatureCapabilities
		accepted = append(accepted, write)
	}
	if len(accepted) == 0 {
		return
	}
	// At four snapshots per second a 1,200-node fleet reporting every
	// 15 seconds shares about twenty updates per write. Small installations
	// and the first update after an idle interval incur no batching delay.
	if len(f.nodes) >= 128 {
		f.nextHeartbeatCommit = time.Now().Add(250 * time.Millisecond)
	}
	err := f.save()
	if err != nil {
		for id, original := range originals {
			f.nodes[id] = original
		}
	}
	for _, write := range accepted {
		write.done <- err
	}
}
