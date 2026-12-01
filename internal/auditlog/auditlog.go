// Package auditlog implements a bounded-read, append-only, HMAC-chained audit
// trail. Each record authenticates the previous record so deletion, insertion,
// or mutation is detected during startup and verification.
package auditlog

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Event struct {
	Sequence  uint64            `json:"sequence"`
	Timestamp time.Time         `json:"timestamp"`
	Action    string            `json:"action"`
	Actor     string            `json:"actor"`
	Role      string            `json:"role,omitempty"`
	Resource  string            `json:"resource"`
	Outcome   string            `json:"outcome"`
	RemoteIP  string            `json:"remote_ip,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
	Previous  string            `json:"previous_hash,omitempty"`
	Hash      string            `json:"hash"`
}

type Logger interface {
	Append(Event) (Event, error)
	List(limit int) []Event
	Verify() error
	Close() error
}

type ChainLog struct {
	mu          sync.Mutex
	path        string
	key         []byte
	file        *os.File
	events      []Event
	rotateBytes int64
	activeBytes int64
	archiveMu   sync.Mutex // serializes archive scans and compression
	stateMu     sync.Mutex
	state       ArchiveStatus
	wake        chan struct{}
	stop        chan struct{}
	finished    chan struct{}
	closed      bool
	next        int // index of the next write in the bounded read window
}

func NewChainLog(path string, key []byte) (*ChainLog, error) {
	return Open(path, key, 0)
}

// Open opens the existing chain and enables automatic segment archival. A zero
// segment size selects the default. Legacy one-file logs migrate on append.
func Open(path string, key []byte, segmentBytes int64) (*ChainLog, error) {
	if segmentBytes < 0 {
		return nil, errors.New("negative audit segment size")
	}
	if segmentBytes == 0 {
		segmentBytes = 8 << 20
	}
	if len(key) < 32 {
		return nil, errors.New("audit HMAC key must contain at least 32 bytes")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, err
	}
	log := &ChainLog{path: path, key: append([]byte(nil), key...), rotateBytes: segmentBytes, wake: make(chan struct{}, 1), stop: make(chan struct{}), finished: make(chan struct{})}
	if err := os.MkdirAll(log.archiveDir(), 0700); err != nil {
		return nil, err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return nil, err
	}

	if _, err := log.scanChain(log.remember); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	if err = log.initArchiveSizes(); err != nil {
		file.Close()
		return nil, err
	}
	log.activeBytes = info.Size()
	log.file = file
	log.state.VerifiedAt = time.Now().UTC()
	go log.maintain()
	log.signal()
	return log, nil
}

func eventHash(key []byte, event Event) (string, error) {
	event.Hash = ""
	encoded, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(encoded)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (l *ChainLog) scanChain(visit func(Event)) (Event, error) {
	segments, err := l.segments()
	if err != nil {
		return Event{}, err
	}
	visit, check, err := l.checkAnchor(segments, visit)
	if err != nil {
		return Event{}, err
	}
	last, err := l.readSegments(segments, visit)
	if err != nil {
		return last, err
	}
	file, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return last, check()
	}
	if err != nil {
		return last, err
	}
	defer file.Close()
	last, err = l.verifyReader(file, last, visit)
	if err != nil {
		return last, err
	}
	return last, check()
}

func (l *ChainLog) verifyReader(reader io.Reader, last Event, visit func(Event)) (Event, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 16<<10), 1<<20)
	previous := last.Hash
	sequence := last.Sequence
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return last, fmt.Errorf("audit record decode: %w", err)
		}
		expected, err := eventHash(l.key, event)
		if err != nil || !hmac.Equal([]byte(expected), []byte(event.Hash)) || event.Previous != previous || event.Sequence != sequence+1 {
			return last, fmt.Errorf("audit chain verification failed at sequence %d", event.Sequence)
		}
		if visit != nil {
			visit(event)
		}
		last = event
		previous = event.Hash
		sequence = event.Sequence
	}
	return last, scanner.Err()
}

// API reads are bounded to the latest 1,000 events. Older events remain in
// the append-only chain and are still authenticated from disk on verification.
func (l *ChainLog) remember(event Event) {
	if len(l.events) < 1000 {
		l.events = append(l.events, event)
	} else {
		l.events[l.next] = event
	}
	l.next = (l.next + 1) % 1000
}
func (l *ChainLog) latest() Event {
	if len(l.events) == 0 {
		return Event{}
	}
	return l.events[(l.next+len(l.events)-1)%len(l.events)]
}

func (l *ChainLog) Append(event Event) (Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return Event{}, errors.New("audit log closed")
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	last := l.latest()
	event.Sequence = last.Sequence + 1
	event.Previous = last.Hash
	if event.Actor == "" {
		event.Actor = "anonymous"
	}
	if event.Outcome == "" {
		event.Outcome = "success"
	}
	hash, err := eventHash(l.key, event)
	if err != nil {
		return Event{}, err
	}
	event.Hash = hash
	encoded, err := json.Marshal(event)
	if err != nil {
		return Event{}, err
	}
	if len(encoded) >= 1<<20 {
		return Event{}, errors.New("audit event exceeds verification record size")
	}
	if l.activeBytes > 0 && l.activeBytes+int64(len(encoded))+1 > l.rotateBytes {
		if err = l.rotateLocked(last.Sequence); err != nil {
			l.stateMu.Lock()
			l.state.WriteError = err.Error()
			l.stateMu.Unlock()
			return Event{}, err
		}
	}
	if _, err = l.file.Write(append(encoded, '\n')); err != nil {
		l.stateMu.Lock()
		l.state.WriteError = err.Error()
		l.stateMu.Unlock()
		_ = l.file.Close()
		l.file = nil
		return Event{}, err
	}
	if err = l.file.Sync(); err != nil {
		l.stateMu.Lock()
		l.state.WriteError = err.Error()
		l.stateMu.Unlock()
		_ = l.file.Close()
		l.file = nil
		return Event{}, err
	}
	l.stateMu.Lock()
	l.state.WriteError = ""
	l.stateMu.Unlock()
	l.activeBytes += int64(len(encoded)) + 1
	l.remember(event)
	return event, nil
}

func (l *ChainLog) List(limit int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	limit = min(limit, len(l.events))
	out := make([]Event, limit)
	for i := range out {
		out[i] = l.events[(l.next+len(l.events)-1-i)%len(l.events)]
	}
	return out
}

func (l *ChainLog) Verify() (result error) {
	l.archiveMu.Lock()
	defer l.archiveMu.Unlock()
	defer func() {
		l.stateMu.Lock()
		defer l.stateMu.Unlock()
		l.state.VerifiedAt = time.Now().UTC()
		l.state.VerificationError = ""
		if result != nil {
			l.state.VerificationError = result.Error()
		}
	}()
	l.mu.Lock()
	file, err := os.Open(l.path)
	if err != nil {
		l.mu.Unlock()
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	head := l.latest()
	expected := head.Hash
	// Capture the segment list and active inode in the same rotation epoch.
	segments, listErr := l.segments()
	visit, check, anchorErr := l.checkAnchor(segments, nil)
	l.mu.Unlock()
	if anchorErr != nil {
		return anchorErr
	}
	if listErr != nil {
		return listErr
	}
	if err != nil {
		return err
	}
	// Verify the prefix committed when the request began while new events append.
	tail, err := l.readSegments(segments, visit)
	if err != nil {
		return err
	}
	tail, err = l.verifyReader(io.LimitReader(file, info.Size()), tail, visit)
	if err != nil {
		return err
	}
	if err = check(); err != nil {
		return err
	}
	if tail.Hash != expected {
		return errors.New("audit chain tail differs from the last recorded event")
	}
	return nil
}

// LogAuditEvent adapts middleware-shaped audit events through JSON so auditlog
// remains independent from HTTP middleware and cannot form an import cycle.
func (l *ChainLog) LogAuditEvent(value interface{}) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var legacy LegacyEvent
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	outcome := "failure"
	if legacy.Success {
		outcome = "success"
	}
	_, err = l.Append(Event{Timestamp: legacy.Timestamp, Action: legacy.Action, Actor: legacy.Username, Role: legacy.Role, Resource: legacy.Resource, Outcome: outcome, RemoteIP: legacy.RemoteIP, RequestID: legacy.RequestID, Details: map[string]string{"detail": legacy.Error}})
	return err
}

func (l *ChainLog) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		<-l.finished
		return nil
	}
	l.closed = true
	var err error
	if l.file != nil {
		err = l.file.Close()
	}
	l.file = nil
	close(l.stop)
	l.mu.Unlock()
	<-l.finished
	return err
}

// LegacyEvent and adapters keep older validation callers source-compatible
// without reintroducing the auditlog<->middleware import cycle.
type LegacyEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	Action    string    `json:"action"`
	Resource  string    `json:"resource"`
	RemoteIP  string    `json:"remote_ip"`
	UserAgent string    `json:"user_agent"`
	Success   bool      `json:"success"`
	Error     string    `json:"error,omitempty"`
	RequestID string    `json:"request_id"`
}

type MemoryAuditLogger struct {
	mu     sync.RWMutex
	events []LegacyEvent
}

func NewMemoryAuditLogger() *MemoryAuditLogger { return &MemoryAuditLogger{} }
func (m *MemoryAuditLogger) LogAuditEvent(value interface{}) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var event LegacyEvent
	if err = json.Unmarshal(data, &event); err != nil {
		return err
	}
	m.mu.Lock()
	m.events = append(m.events, event)
	m.mu.Unlock()
	return nil
}
func (m *MemoryAuditLogger) GetEvents() []LegacyEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]LegacyEvent, len(m.events))
	copy(out, m.events)
	return out
}
func (m *MemoryAuditLogger) Clear() { m.mu.Lock(); m.events = nil; m.mu.Unlock() }

type FileAuditLogger struct{ chain *ChainLog }

func NewFileAuditLogger(path string) (*FileAuditLogger, error) {
	key := sha256.Sum256([]byte("compatibility:" + path))
	chain, err := NewChainLog(path, key[:])
	if err != nil {
		return nil, err
	}
	return &FileAuditLogger{chain: chain}, nil
}
func (f *FileAuditLogger) LogAuditEvent(value interface{}) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var legacy LegacyEvent
	if err = json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	outcome := "failure"
	if legacy.Success {
		outcome = "success"
	}
	_, err = f.chain.Append(Event{Timestamp: legacy.Timestamp, Action: legacy.Action, Actor: legacy.Username, Role: legacy.Role, Resource: legacy.Resource, Outcome: outcome, RemoteIP: legacy.RemoteIP, RequestID: legacy.RequestID, Details: map[string]string{"error": legacy.Error}})
	return err
}
func (f *FileAuditLogger) Close() error { return f.chain.Close() }
