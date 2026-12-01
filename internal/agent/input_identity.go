package agent

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func deliverySourceIdentity(nodeID, path string, state cursor) string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d", nodeID, path, state.Device, state.Inode, state.Generation)))
	return fmt.Sprintf("%x", hash[:24])
}

// Each tail owns its cache. Offsets and event numbers change on every row;
// only the file generation, file identity, path and node identify the source.
type deliveryIdentityCache struct {
	node, path    string
	device, inode uint64
	generation    int64
	encoded       [64]byte
}

func (c *deliveryIdentityCache) recordID(node, path string, state cursor) string {
	if c.encoded[0] == 0 || c.node != node || c.path != path || c.device != state.Device || c.inode != state.Inode || c.generation != state.Generation {
		copy(c.encoded[:48], deliverySourceIdentity(node, path, state))
		c.node, c.path = node, path
		c.device, c.inode, c.generation = state.Device, state.Inode, state.Generation
	}
	var ordinal [8]byte
	binary.BigEndian.PutUint64(ordinal[:], uint64(state.Events))
	hex.Encode(c.encoded[48:], ordinal[:])
	return string(c.encoded[:])
}

func quarantineDeliveryID(deliveryID string) string {
	digest := sha256.Sum256([]byte(deliveryID))
	return "q-" + hex.EncodeToString(digest[:16])
}

// One physical source must have one cursor owner. Repeated paths, symlinks and
// hard links otherwise let independent workers count the same file twice.
func validateDistinctInputs(inputs []InputConfig) error {
	paths := map[string]bool{}
	var files []os.FileInfo
	for _, input := range inputs {
		path, err := filepath.Abs(filepath.Clean(input.Path))
		if err != nil {
			return err
		}
		key := path
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if paths[key] {
			return fmt.Errorf("duplicate input source: %s", input.Path)
		}
		paths[key] = true
		if info, err := os.Stat(path); err == nil {
			for _, prior := range files {
				if os.SameFile(prior, info) {
					return fmt.Errorf("input aliases refer to the same physical source: %s", input.Path)
				}
			}
			files = append(files, info)
		}
	}
	return nil
}
