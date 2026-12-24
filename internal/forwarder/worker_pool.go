package forwarder

import (
	"context"
	"errors"
	"sync"

	"github.com/openesb/forwardmq/internal/dispatcher"
	"github.com/openesb/forwardmq/pkg/contract"
)

type task struct {
	msg       *contract.Message
	committer *dispatcher.OrderedCommitter
}

type workerPool struct {
	tasks   chan task
	workers sync.WaitGroup
	run     func(context.Context, task)
}

func newWorkerPool(workers int, run func(context.Context, task)) *workerPool {
	if workers < 1 {
		workers = 1
	}
	return &workerPool{
		tasks: make(chan task, workers*2),
		run:   run,
	}
}

func (p *workerPool) Start(ctx context.Context, workers int) {
	for i := 0; i < workers; i++ {
		p.workers.Add(1)
		go func() {
			defer p.workers.Done()
			for item := range p.tasks {
				p.run(ctx, item)
			}
		}()
	}
}

func (p *workerPool) Submit(ctx context.Context, msg *contract.Message, committer *dispatcher.OrderedCommitter) error {
	if msg == nil {
		return errors.New("cannot submit nil message")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case p.tasks <- task{msg: msg, committer: committer}:
		return nil
	}
}

func (p *workerPool) Close() {
	close(p.tasks)
}

func (p *workerPool) Wait() {
	p.workers.Wait()
}
