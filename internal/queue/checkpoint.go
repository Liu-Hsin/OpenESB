package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type checkpoint struct {
	Committed int64 `json:"committed"`
}

func readCheckpoint(dir string, partition int32) (int64, error) {
	path := checkpointPath(dir, partition)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return -1, nil
	}
	if err != nil {
		return -1, fmt.Errorf("read checkpoint %s: %w", path, err)
	}
	var cp checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return -1, fmt.Errorf("decode checkpoint %s: %w", path, err)
	}
	if cp.Committed < -1 {
		return -1, fmt.Errorf("invalid committed offset in %s", path)
	}
	return cp.Committed, nil
}

func writeCheckpoint(dir string, partition int32, committed int64) error {
	data, err := json.Marshal(checkpoint{Committed: committed})
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	path := checkpointPath(dir, partition)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create checkpoint temp file: %w", err)
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close checkpoint: %w", closeErr)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace checkpoint: %w", err)
	}
	return nil
}

func checkpointPath(dir string, partition int32) string {
	return filepath.Join(dir, fmt.Sprintf("checkpoint-%04d.json", partition))
}
