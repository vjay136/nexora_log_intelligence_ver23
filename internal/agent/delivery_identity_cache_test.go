package agent

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestDeliveryIdentityCompatibleAcrossFileChanges(t *testing.T) {
	var cache deliveryIdentityCache
	states := []cursor{
		{}, {Events: 1}, {Events: 512, Offset: 1024},
		{Device: 5, Inode: 12}, {Device: 5, Inode: 12, Generation: 1},
		{Device: 5, Inode: 16, Generation: 1}, {Device: 6, Inode: 16, Generation: 1},
	}
	var saved, expected []string
	for _, node := range []string{"node-a", "node-b"} {
		for _, path := range []string{"/log/a", "/log/b"} {
			for _, state := range states {
				got := cache.recordID(node, path, state)
				want := fmt.Sprintf("%s%016x", deliverySourceIdentity(node, path, state), uint64(state.Events))
				saved, expected = append(saved, got), append(expected, want)
				hash := fmt.Sprintf("%x", sha256.Sum256([]byte(want)))
				if quarantineDeliveryID(got) != "q-"+hash[:32] {
					t.Fatal("quarantine identity changed")
				}
			}
		}
	}
	for i := range saved {
		if saved[i] != expected[i] {
			t.Fatal("queued identity changed after cache reuse", i)
		}
	}
}
