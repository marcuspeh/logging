package consumer

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"

	"github.com/marcuspeh/logging-backend/internal/model"
)

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

func TestDecodeValid(t *testing.T) {
	ts := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	body, _ := json.Marshal(model.LogEvent{
		Timestamp: ts,
		Project:   "billing",
		LogID:     "req-1",
		Level:     "INFO",
		Message:   "ok",
	})
	ev, err := Decode(body)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !ev.Timestamp.Equal(ts) {
		t.Errorf("timestamp = %v, want %v", ev.Timestamp, ts)
	}
	if ev.Project != "billing" || ev.LogID != "req-1" || ev.Level != "INFO" || ev.Message != "ok" {
		t.Errorf("decoded event mismatch: %+v", ev)
	}
}

func TestDecodeEmptyCallerIsFine(t *testing.T) {
	// A SDK with caller capture disabled emits "" explicitly. The
	// decoder must accept it and the field round-trips to "".
	body := []byte(`{"timestamp":"2026-09-06T10:00:00Z","project":"p","logid":"l","level":"INFO","message":"m","caller":""}`)
	ev, err := Decode(body)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if ev.Caller != "" {
		t.Errorf("Caller = %q, want \"\"", ev.Caller)
	}
}

func TestDecodeRoundTripsCaller(t *testing.T) {
	ts := time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)
	body, _ := json.Marshal(model.LogEvent{
		Timestamp: ts,
		Project:   "billing",
		LogID:     "req-1",
		Level:     "INFO",
		Message:   "ok",
		Caller:    "checkout.go:42",
	})
	ev, err := Decode(body)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if ev.Caller != "checkout.go:42" {
		t.Errorf("Caller = %q, want %q", ev.Caller, "checkout.go:42")
	}
}

func TestDecodeBackfillsTimestamp(t *testing.T) {
	body, _ := json.Marshal(map[string]string{
		"project": "p", "logid": "l", "level": "INFO", "message": "m",
	})
	before := time.Now().UTC()
	ev, err := Decode(body)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	after := time.Now().UTC()
	if ev.Timestamp.Before(before) || ev.Timestamp.After(after) {
		t.Errorf("backfilled timestamp %v not in [%v, %v]", ev.Timestamp, before, after)
	}
}

func TestDecodeMissingRequired(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"bad json", `not-json`, "decode json"},
		{"missing project", `{"logid":"l","level":"INFO","message":"m"}`, "project is required"},
		{"missing logid", `{"project":"p","level":"INFO","message":"m"}`, "logid is required"},
		{"missing level", `{"project":"p","logid":"l","message":"m"}`, "level is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode([]byte(tc.body))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !bytes.Contains([]byte(err.Error()), []byte(tc.want)) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	sink := &fakeSink{}
	if _, err := New(Options{}, sink); err == nil {
		t.Error("expected error for empty brokers")
	}
	if _, err := New(Options{Brokers: []string{"x:1"}}, sink); err == nil {
		t.Error("expected error for empty topic")
	}
	if _, err := New(Options{Brokers: []string{"x:1"}, Topic: "t"}, sink); err == nil {
		t.Error("expected error for empty group id")
	}
	if _, err := New(Options{Brokers: []string{"x:1"}, Topic: "t", GroupID: "g"}, nil); err == nil {
		t.Error("expected error for nil sink")
	}
}

func TestNewDefaultsLogger(t *testing.T) {
	c, err := New(Options{Brokers: []string{"x:1"}, Topic: "t", GroupID: "g"}, &fakeSink{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.logger == nil {
		t.Error("expected default logger to be assigned")
	}
}

func TestStatsZero(t *testing.T) {
	c, err := New(Options{Brokers: []string{"x:1"}, Topic: "t", GroupID: "g", Logger: silentLogger()}, &fakeSink{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d, s := c.Stats()
	if d != 0 || s != 0 {
		t.Errorf("Stats = (%d, %d), want (0, 0)", d, s)
	}
}

type fakeSink struct {
	written int
	durable uint64
}

func (f *fakeSink) Write(ev model.LogEvent) error {
	f.written++
	_ = ev
	return nil
}

func (f *fakeSink) WrittenSeq() uint64 { return uint64(f.written) }
func (f *fakeSink) DurableSeq() uint64 { return f.durable }
func (f *fakeSink) Seal() error {
	f.durable = uint64(f.written)
	return nil
}

func TestCommitTrackerReleasesOnlyDurablePrefix(t *testing.T) {
	tr := newCommitTracker()
	tr.add(kafka.Message{Partition: 0, Offset: 0}, 1)
	tr.add(kafka.Message{Partition: 1, Offset: 0}, 2)
	tr.add(kafka.Message{Partition: 0, Offset: 1}, 3)

	if got := tr.takeDurable(0); len(got) != 0 {
		t.Fatalf("takeDurable(0) = %v, want none", got)
	}
	got := tr.takeDurable(2)
	if len(got) != 2 {
		t.Fatalf("takeDurable(2) returned %d messages, want 2", len(got))
	}
	byPart := map[int]kafka.Message{}
	for _, m := range got {
		byPart[m.Partition] = m
	}
	if byPart[0].Offset != 0 || byPart[1].Offset != 0 {
		t.Errorf("unexpected committed offsets: %+v", byPart)
	}
	got = tr.takeDurable(3)
	if len(got) != 1 || got[0].Partition != 0 || got[0].Offset != 1 {
		t.Errorf("takeDurable(3) = %+v, want partition 0 offset 1", got)
	}
}

func TestCommitTrackerHoldsPoisonBehindUnsealedEvent(t *testing.T) {
	tr := newCommitTracker()
	tr.add(kafka.Message{Partition: 0, Offset: 0}, 1) // valid, unsealed
	tr.add(kafka.Message{Partition: 0, Offset: 1}, 0) // poison pill
	tr.add(kafka.Message{Partition: 0, Offset: 2}, 2) // valid, unsealed

	if got := tr.takeDurable(0); len(got) != 0 {
		t.Fatalf("takeDurable(0) = %+v, want none (poison must wait for offset 0)", got)
	}
	got := tr.takeDurable(1)
	if len(got) != 1 || got[0].Offset != 1 {
		t.Fatalf("takeDurable(1) = %+v, want offset 1 (commits 0 and poison 1)", got)
	}
	got = tr.takeDurable(2)
	if len(got) != 1 || got[0].Offset != 2 {
		t.Fatalf("takeDurable(2) = %+v, want offset 2", got)
	}
}
