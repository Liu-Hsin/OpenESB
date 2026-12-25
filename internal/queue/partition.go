package queue

import (
	"fmt"
	"hash/fnv"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openesb/forwardmq/pkg/contract"
)

const dlqPartitionID int32 = 1<<31 - 1

type partition struct {
	id         int32
	dir        string
	mu         sync.RWMutex
	enqueueMu  sync.Mutex
	commitMu   sync.Mutex
	cond       *sync.Cond
	ring       *RingBuffer
	committed  int64
	next       int64
	published  int64
	reserved   int
	pending    map[int64]*contract.Message
	failed     map[int64]struct{}
	publishErr error
	pendingWG  sync.WaitGroup
	writer     *walWriter
	dlqCount   int64
	dlqCounts  []int64
	fullSince  time.Time
	isDLQ      bool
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
