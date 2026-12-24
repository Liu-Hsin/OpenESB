package queue

import (
	"fmt"
	"hash/fnv"
	"net/url"
	"strings"
	"sync"

	"github.com/openesb/forwardmq/pkg/contract"
)

type partition struct {
	id        int32
	dir       string
	mu        sync.RWMutex
	enqueueMu sync.Mutex
	commitMu  sync.Mutex
	ring      *RingBuffer
	committed int64
	next      int64
	writer    *walWriter
	dlqCount  int64
}

func routePartition(targetURL string, count int) (int32, error) {
	u, err := url.Parse(targetURL)
	if err != nil || u.Hostname() == "" || count < 1 {
		return 0, fmt.Errorf("%w: invalid target URL", contract.ErrInvalidParam)
	}
	host := strings.ToLower(u.Hostname())
	h := fnv.New32a()
	_, _ = h.Write([]byte(host))
	return int32(h.Sum32() % uint32(count)), nil
}
