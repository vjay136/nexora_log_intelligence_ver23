package auditlog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArchiveRotationRecoveryAndTamper(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	key := bytes.Repeat([]byte{0x18}, 32)
	l, err := Open(path, key, 1700)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 45; i++ {
		if _, err = l.Append(Event{Action: "fixture", Resource: strings.Repeat("x", 280)}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for l.Status().ArchivedSegments < 10 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err = l.Verify(); err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	archives, err := filepath.Glob(path + ".archive/*.gz")
	if err != nil || len(archives) < 10 {
		t.Fatalf("archives=%v error=%v", archives, err)
	}
	reopened, err := Open(path, key, 1700)
	if err != nil {
		t.Fatal(err)
	}
	rows := reopened.List(100)
	if len(rows) != 45 || rows[0].Sequence != 45 || rows[44].Sequence != 1 {
		t.Fatalf("bad restored window: %d", len(rows))
	}
	next, err := reopened.Append(Event{Action: "continued"})
	if err != nil || next.Sequence != 46 || next.Previous != rows[0].Hash {
		t.Fatalf("bad continuation: %v %v", next, err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(archives[len(archives)/2]); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(path, key, 1700); err == nil {
		t.Fatal("deleted middle archive accepted")
	}
}

func TestArchiveCrashBeforeActiveReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	key := bytes.Repeat([]byte{8}, 32)
	l, err := Open(path, key, 300)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Append(Event{Action: "first"}); err != nil {
		t.Fatal(err)
	}
	// Simulate the crash boundary after sealing the active file and before the
	// empty replacement is created; the saved checkpoint must anchor the chain.
	l.mu.Lock()
	err = l.writeAnchor()
	l.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	sealed := filepath.Join(path+".archive", "00000000000000000001.jsonl")
	if err = os.Rename(path, sealed); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, key, 300)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Append(Event{Action: "second"}); err != nil {
		t.Fatal(err)
	}
	if err = reopened.Verify(); err != nil {
		t.Fatal(err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(path + ".archive")
	for _, entry := range entries {
		if err = os.Remove(filepath.Join(path+".archive", entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(path, key, 300); err == nil {
		t.Fatal("checkpoint ignored on archived suffix deletion")
	}
}

func TestAuditDiskPressure(t *testing.T) {
	for _, tc := range []struct {
		free, total uint64
		want        string
	}{
		{0, 0, "unknown"}, {15 << 30, 20 << 30, "ok"}, {2 << 30, 20 << 30, "warning"}, {1 << 30, 20 << 30, "critical"},
		{250 << 20, 1 << 30, "warning"}, {100 << 20, 1 << 30, "critical"},
	} {
		if got := diskPressure(tc.free, tc.total); got != tc.want {
			t.Errorf("free=%d total=%d state=%s want=%s", tc.free, tc.total, got, tc.want)
		}
	}
}
func TestConcurrentArchiveVerificationAndCorruptCompressedMember(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(path, bytes.Repeat([]byte{1}, 32), 1800)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 80; i++ {
			if _, err := l.Append(Event{Action: "concurrent", Resource: strings.Repeat("q", 300)}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 5; i++ {
		if err := l.Verify(); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for l.Status().PendingSegments > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status := l.Status()
	if status.PendingSegments != 0 || status.ArchivedSegments < 5 {
		t.Fatalf("archival backlog: %+v", status)
	}
	files, _ := filepath.Glob(path + ".archive/*.gz")
	payload, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	corrupted := append([]byte(nil), payload...)
	corrupted[len(corrupted)-5] ^= 4
	if err = os.WriteFile(files[0], corrupted, 0600); err != nil {
		t.Fatal(err)
	}
	if err = l.Verify(); err == nil || l.Status().VerificationError == "" {
		t.Fatal("corrupt compressed bytes were accepted")
	}
	if err = os.WriteFile(files[0], payload, 0600); err != nil {
		t.Fatal(err)
	}
	if err = l.Verify(); err != nil || l.Status().VerificationError != "" {
		t.Fatalf("restored archive verification: %v", err)
	}
}
func TestArchiveWriteFailureRetainsRawForRetry(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "sealed.jsonl")
	original := bytes.Repeat([]byte("recoverable audit fixture\n"), 100)
	if err := os.WriteFile(raw, original, 0600); err != nil {
		t.Fatal(err)
	}
	// Force the temporary compressed file open to fail even as root.
	if err := os.Mkdir(raw+".gz.tmp", 0700); err != nil {
		t.Fatal(err)
	}
	l := &ChainLog{path: filepath.Join(dir, "audit")}
	if err := l.compress(raw); err == nil {
		t.Fatal("expected temporary write failure")
	}
	persisted, err := os.ReadFile(raw)
	if err != nil || !bytes.Equal(persisted, original) {
		t.Fatalf("lost raw segment: %v", err)
	}
	if err = os.Remove(raw + ".gz.tmp"); err != nil {
		t.Fatal(err)
	}
	actualRaw := filepath.Join(l.archiveDir(), "00000000000000000001.jsonl")
	if err = os.MkdirAll(l.archiveDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(raw, actualRaw); err != nil {
		t.Fatal(err)
	}
	if err = l.compress(actualRaw); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(actualRaw + ".gz"); err != nil {
		t.Fatal(err)
	}
}
