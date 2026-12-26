// Package consumer reads log events from Kafka and hands them to a Sink.
//
// Delivery semantics (PLAN §4): at-least-once. The Kafka offset is committed
// only after the Sink reports the event sealed durably to disk. Decode
// failures are treated as poison pills — logged and skipped once earlier
// events in their partition are durable — so one bad row cannot stall the
// consumer.
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"time"

	"github.com/segmentio/kafka-go"

	"github.com/marcuspeh/logging-backend/internal/model"
)

// Sink is the minimal contract the consumer needs from a Parquet writer.
// Offsets are committed only once DurableSeq covers the written event,
// so an event is never acknowledged before it is on disk.
type Sink interface {
	Write(ev model.LogEvent) error
	WrittenSeq() uint64
	DurableSeq() uint64
	Seal() error
}

const (
	commitPollInterval = 1 * time.Second
	finalCommitTimeout = 5 * time.Second
)

type pendingCommit struct {
	msg kafka.Message
	seq uint64 // 0 means the message was skipped (poison pill)
}

// commitTracker keeps per-partition message order and releases only the
// prefix whose events are durable. Kafka commits an offset for a whole
// partition, so a poison pill that follows an unsealed event must not be
// committed ahead of it.
type commitTracker struct {
	queues map[int][]pendingCommit
}

func newCommitTracker() *commitTracker {
	return &commitTracker{queues: make(map[int][]pendingCommit)}
}

func (t *commitTracker) add(msg kafka.Message, seq uint64) {
	t.queues[msg.Partition] = append(t.queues[msg.Partition], pendingCommit{msg: msg, seq: seq})
}

// takeDurable removes and returns the last message of each partition's
// durable prefix. Passing those messages to CommitMessages advances each
// partition's committed offset past the whole prefix.
func (t *commitTracker) takeDurable(durableSeq uint64) []kafka.Message {
	parts := make([]int, 0, len(t.queues))
	for p := range t.queues {
		parts = append(parts, p)
	}
	sort.Ints(parts)

	var out []kafka.Message
	for _, p := range parts {
		q := t.queues[p]
		n := 0
		for n < len(q) && (q[n].seq == 0 || q[n].seq <= durableSeq) {
			n++
		}
		if n == 0 {
			continue
		}
		out = append(out, q[n-1].msg)
		rest := append([]pendingCommit(nil), q[n:]...)
		if len(rest) == 0 {
			delete(t.queues, p)
		} else {
			t.queues[p] = rest
		}
	}
	return out
}

type config struct {
	brokers []string
	topic   string
	groupID string
}

// Consumer pulls messages from a Kafka topic and forwards decoded events
// to a Sink.
type Consumer struct {
	cfg     config
	sink    Sink
	logger  *slog.Logger
	decoded int64
	skipped int64
}

// Options configures a Consumer.
type Options struct {
	Brokers []string
	Topic   string
	GroupID string
	Logger  *slog.Logger
}

// New builds a Consumer.
func New(opts Options, sink Sink) (*Consumer, error) {
	if len(opts.Brokers) == 0 {
		return nil, errors.New("consumer: at least one broker required")
	}
	if opts.Topic == "" {
		return nil, errors.New("consumer: topic required")
	}
	if opts.GroupID == "" {
		return nil, errors.New("consumer: group id required")
	}
	if sink == nil {
		return nil, errors.New("consumer: sink required")
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Consumer{
		cfg: config{
			brokers: append([]string(nil), opts.Brokers...),
			topic:   opts.Topic,
			groupID: opts.GroupID,
		},
		sink:   sink,
		logger: logger,
	}, nil
}

// Run blocks until ctx is cancelled. Returns nil on graceful shutdown;
// non-nil errors for unrecoverable Kafka failures.
func (c *Consumer) Run(ctx context.Context) error {
	r := kafka.NewReader(kafka.ReaderConfig{
		Brokers:        c.cfg.brokers,
		Topic:          c.cfg.topic,
		GroupID:        c.cfg.groupID,
		MinBytes:       1,
		MaxBytes:       10 << 20,
		CommitInterval: 0,
		MaxWait:        500 * time.Millisecond,
		StartOffset:    kafka.FirstOffset,
	})
	defer r.Close()

	// Fetch in a goroutine so the main loop can also wake on a timer to
	// commit offsets once the writer seals a file, even when no new
	// messages are arriving.
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	msgCh := make(chan kafka.Message)
	fetchErrCh := make(chan error, 1)
	fetchDone := make(chan struct{})
	go func() {
		defer close(fetchDone)
		for {
			msg, err := r.FetchMessage(fetchCtx)
			if err != nil {
				fetchErrCh <- err
				return
			}
			select {
			case msgCh <- msg:
			case <-fetchCtx.Done():
				return
			}
		}
	}()
	defer func() {
		cancelFetch()
		<-fetchDone
	}()

	tracker := newCommitTracker()
	ticker := time.NewTicker(commitPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			c.finish(r, tracker)
			return nil
		case err := <-fetchErrCh:
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) {
				c.finish(r, tracker)
				return nil
			}
			return fmt.Errorf("consumer: fetch: %w", err)
		case msg := <-msgCh:
			if err := c.processMessage(msg, tracker); err != nil {
				return err
			}
			if err := c.commitDurable(ctx, r, tracker); err != nil {
				return err
			}
		case <-ticker.C:
			if err := c.commitDurable(ctx, r, tracker); err != nil {
				return err
			}
		}
	}
}

func (c *Consumer) processMessage(msg kafka.Message, tracker *commitTracker) error {
	ev, decErr := Decode(msg.Value)
	if decErr != nil {
		c.skipped++
		c.logger.Warn("skipping poison-pill message",
			"offset", msg.Offset,
			"partition", msg.Partition,
			"err", decErr,
		)
		// seq 0 marks no durability dependency; the tracker still holds
		// it behind any earlier unsealed event in the same partition.
		tracker.add(msg, 0)
		return nil
	}

	if werr := c.sink.Write(ev); werr != nil {
		return fmt.Errorf("consumer: sink write: %w", werr)
	}
	c.decoded++
	tracker.add(msg, c.sink.WrittenSeq())
	return nil
}

// finish seals any buffered events and commits the offsets they cover so
// a graceful shutdown doesn't replay an already-persisted batch.
func (c *Consumer) finish(r *kafka.Reader, tracker *commitTracker) {
	if err := c.sink.Seal(); err != nil {
		c.logger.Warn("sealing sink on shutdown", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalCommitTimeout)
	defer cancel()
	if err := c.commitDurable(ctx, r, tracker); err != nil {
		c.logger.Warn("final offset commit failed", "err", err)
	}
}

func (c *Consumer) commitDurable(ctx context.Context, r *kafka.Reader, tracker *commitTracker) error {
	msgs := tracker.takeDurable(c.sink.DurableSeq())
	if len(msgs) == 0 {
		return nil
	}
	if err := r.CommitMessages(ctx, msgs...); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return fmt.Errorf("consumer: commit: %w", err)
	}
	return nil
}

// Stats returns counters useful for logging / metrics.
func (c *Consumer) Stats() (decoded, skipped int64) {
	return c.decoded, c.skipped
}

// Decode parses a Kafka message body into a LogEvent. Missing timestamps
// are filled with time.Now().UTC(). Required string fields (project, logid,
// level) cause an error when empty.
func Decode(payload []byte) (model.LogEvent, error) {
	var ev model.LogEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return ev, fmt.Errorf("decode json: %w", err)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Project == "" {
		return ev, errors.New("decode: project is required")
	}
	if ev.LogID == "" {
		return ev, errors.New("decode: logid is required")
	}
	if ev.Level == "" {
		return ev, errors.New("decode: level is required")
	}
	return ev, nil
}
