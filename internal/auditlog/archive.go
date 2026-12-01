package auditlog

import (
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ArchiveStatus struct {
	Status             string    `json:"status"`
	VerifiedAt         time.Time `json:"verified_at"`
	VerificationError  string    `json:"verification_error,omitempty"`
	WriteError         string    `json:"write_error,omitempty"`
	ArchiveError       string    `json:"archive_error,omitempty"`
	SegmentBytes       int64     `json:"segment_bytes"`
	ActiveBytes        int64     `json:"active_bytes"`
	ArchivedSegments   int       `json:"archived_segments"`
	ArchivedBytes      int64     `json:"archived_bytes"`
	PendingSegments    int       `json:"pending_segments"`
	DiskStatus         string    `json:"disk_status"`
	DiskAvailableBytes uint64    `json:"disk_available_bytes"`
	DiskTotalBytes     uint64    `json:"disk_total_bytes"`
}

func (l *ChainLog) archiveDir() string { return l.path + ".archive" }

func (l *ChainLog) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// A signed copy of the last event selected for rotation anchors a sealed suffix
// even across restart with an empty active file. A crash before rename leaves
// the anchored event in the still-active file.
func (l *ChainLog) writeAnchor() error {
	event := l.latest()
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	name := l.path + ".checkpoint"
	tmp := name + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, writeErr := f.Write(data)
	if err = errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(tmp, name); err != nil {
		return err
	}
	return syncDir(filepath.Dir(name))
}
func (l *ChainLog) checkAnchor(segments []segment, visit func(Event)) (func(Event), func() error, error) {
	data, err := os.ReadFile(l.path + ".checkpoint")
	if errors.Is(err, os.ErrNotExist) && len(segments) == 0 {
		return visit, func() error { return nil }, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var anchor Event
	if err = json.Unmarshal(data, &anchor); err != nil {
		return nil, nil, err
	}
	expected, err := eventHash(l.key, anchor)
	if err != nil || anchor.Sequence == 0 || !hmac.Equal([]byte(expected), []byte(anchor.Hash)) {
		return nil, nil, errors.New("invalid audit rotation checkpoint")
	}
	matched := false
	return func(e Event) {
			if e.Sequence == anchor.Sequence && e.Hash == anchor.Hash {
				matched = true
			}
			if visit != nil {
				visit(e)
			}
		}, func() error {
			if !matched {
				return errors.New("audit rotation checkpoint absent from chain")
			}
			return nil
		}, nil
}

func (l *ChainLog) rotateLocked(sequence uint64) error {
	target := filepath.Join(l.archiveDir(), fmt.Sprintf("%020d.jsonl", sequence))
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("audit segment collision or stat failure at %d", sequence)
	}
	if _, err := os.Stat(target + ".gz"); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("audit archive collision or stat failure at %d", sequence)
	}
	if err := l.file.Sync(); err != nil {
		return err
	}
	if err := l.writeAnchor(); err != nil {
		return err
	}
	if err := os.Rename(l.path, target); err != nil {
		return err
	}
	// The previous descriptor points at a sealed segment. Never append to it.
	err := l.file.Close()
	l.file = nil
	if err == nil {
		err = syncDir(l.archiveDir())
	}
	if err == nil {
		err = syncDir(filepath.Dir(l.path))
	}
	if err != nil {
		return err
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if err = syncDir(filepath.Dir(l.path)); err != nil {
		file.Close()
		return err
	}
	l.file = file
	l.activeBytes = 0
	l.stateMu.Lock()
	l.state.PendingSegments++
	l.stateMu.Unlock()
	l.signal()
	return nil
}

type segment struct {
	end             uint64
	raw, compressed string
}

func (l *ChainLog) segments() ([]segment, error) {
	entries, err := os.ReadDir(l.archiveDir())
	if err != nil {
		return nil, err
	}
	grouped := map[uint64]segment{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp") {
			continue
		}
		stem := strings.TrimSuffix(strings.TrimSuffix(name, ".gz"), ".jsonl")
		end, err := strconv.ParseUint(stem, 10, 64)
		base := fmt.Sprintf("%020d.jsonl", end)
		if err != nil || end == 0 || (!entry.Type().IsRegular()) || (name != base && name != base+".gz") {
			return nil, fmt.Errorf("unexpected audit archive entry %q", name)
		}
		item := grouped[end]
		item.end = end
		if name == base {
			item.raw = filepath.Join(l.archiveDir(), name)
		} else {
			item.compressed = filepath.Join(l.archiveDir(), name)
		}
		grouped[end] = item
	}
	out := make([]segment, 0, len(grouped))
	for _, seg := range grouped {
		out = append(out, seg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].end < out[j].end })
	return out, nil
}

func (l *ChainLog) readSegments(segments []segment, visit func(Event)) (Event, error) {
	var tail Event
	for _, seg := range segments {
		name := seg.raw
		if seg.compressed != "" {
			name = seg.compressed
		}
		file, err := os.Open(name)
		if err != nil {
			return tail, err
		}
		var reader io.Reader = file
		if name == seg.compressed {
			gz, err := gzip.NewReader(file)
			if err != nil {
				file.Close()
				return tail, err
			}
			reader = gz
		}
		previous := tail.Sequence
		tail, err = l.verifyReader(reader, tail, visit)
		file.Close()
		if err != nil {
			return tail, err
		}
		if tail.Sequence != seg.end || tail.Sequence <= previous {
			return tail, fmt.Errorf("incomplete audit segment ending at sequence %d", seg.end)
		}
	}
	return tail, nil
}

func (l *ChainLog) maintain() {
	defer close(l.finished)
	tick := time.NewTicker(15 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-l.wake:
		case <-tick.C:
			// Deep verification is separate from browser refresh and serialized with
			// explicit Verify calls. Appends keep running on the active descriptor.
			_ = l.Verify()
		}
		l.archiveMu.Lock()
		err := l.compressPending()
		l.archiveMu.Unlock()
		l.stateMu.Lock()
		if err != nil {
			l.state.ArchiveError = err.Error()
		} else {
			l.state.ArchiveError = ""
		}
		l.stateMu.Unlock()
	}
}

func (l *ChainLog) initArchiveSizes() error {
	segments, err := l.segments()
	if err != nil {
		return err
	}
	for _, seg := range segments {
		if seg.raw != "" {
			l.state.PendingSegments++
		}
		if seg.compressed != "" {
			info, err := os.Stat(seg.compressed)
			if err != nil {
				return err
			}
			l.state.ArchivedBytes += info.Size()
			l.state.ArchivedSegments++
		}
	}
	return nil
}

func (l *ChainLog) compressPending() error {
	all, err := l.segments()
	if err != nil {
		return err
	}
	for _, seg := range all {
		select {
		case <-l.stop:
			return nil
		default:
		}
		if seg.raw == "" {
			continue
		}
		var priorSize int64
		if seg.compressed != "" {
			info, err := os.Stat(seg.compressed)
			if err != nil {
				return err
			}
			priorSize = info.Size()
		}
		if err = l.compress(seg.raw); err != nil {
			return err
		}
		info, err := os.Stat(seg.raw + ".gz")
		if err != nil {
			return err
		}
		l.stateMu.Lock()
		if seg.compressed == "" {
			l.state.ArchivedSegments++
		}
		l.state.ArchivedBytes += info.Size() - priorSize
		if l.state.PendingSegments > 0 {
			l.state.PendingSegments--
		}
		l.stateMu.Unlock()
	}
	return nil
}

func (l *ChainLog) compress(raw string) error {
	input, err := os.Open(raw)
	if err != nil {
		return err
	}
	defer input.Close()
	tmp := raw + ".gz.tmp"
	output, err := os.OpenFile(tmp, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	gz, err := gzip.NewWriterLevel(output, gzip.BestSpeed)
	if err != nil {
		output.Close()
		return err
	}
	expected := sha256.New()
	_, writeErr := io.Copy(gz, io.TeeReader(input, expected))
	zipErr := gz.Close()
	syncErr := output.Sync()
	closeErr := output.Close()
	if err = errors.Join(writeErr, zipErr, syncErr, closeErr); err != nil {
		return err
	}
	// Verify actual persisted compressed content before replacing the sealed raw copy.
	checked, err := os.Open(tmp)
	if err != nil {
		return err
	}
	decoder, err := gzip.NewReader(checked)
	if err != nil {
		checked.Close()
		return err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, decoder)
	err = errors.Join(err, decoder.Close(), checked.Close())
	if err != nil {
		return err
	}
	if string(digest.Sum(nil)) != string(expected.Sum(nil)) {
		return errors.New("compressed audit segment verification failed")
	}
	if err = os.Rename(tmp, raw+".gz"); err != nil {
		return err
	}
	if err = syncDir(l.archiveDir()); err != nil {
		return err
	}
	if err = os.Remove(raw); err != nil {
		return err
	}
	return syncDir(l.archiveDir())
}

func (l *ChainLog) Status() ArchiveStatus {
	l.mu.Lock()
	size := l.activeBytes
	l.mu.Unlock()
	l.stateMu.Lock()
	s := l.state
	l.stateMu.Unlock()
	s.ActiveBytes = size
	s.SegmentBytes = l.rotateBytes
	s.DiskAvailableBytes, s.DiskTotalBytes = filesystemCapacity(l.path)
	s.DiskStatus = diskPressure(s.DiskAvailableBytes, s.DiskTotalBytes)
	s.Status = "ok"
	if s.WriteError != "" || s.ArchiveError != "" || s.VerificationError != "" || s.DiskStatus == "critical" || s.DiskStatus == "warning" {
		s.Status = "degraded"
	}
	return s
}

func diskPressure(available, total uint64) string {
	switch {
	case total == 0:
		return "unknown"
	case available <= total/20 || available < 128<<20:
		return "critical"
	case available <= total/10 || available < 512<<20:
		return "warning"
	default:
		return "ok"
	}
}
