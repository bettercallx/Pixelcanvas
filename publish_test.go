package main

import (
	"context"
	"errors"
	"testing"
)

type flakyBroadcaster struct {
	failures int
	calls    int
	hadTime  bool
}

func (b *flakyBroadcaster) Start(context.Context) error { return nil }

func (b *flakyBroadcaster) Publish(ctx context.Context, _ ChunkCoord, _ []byte) error {
	b.calls++
	_, b.hadTime = ctx.Deadline()
	if b.calls <= b.failures {
		return errors.New("redis busy")
	}
	return nil
}

func TestPublishSavedRetries(t *testing.T) {
	bc := &flakyBroadcaster{failures: publishAttempts - 1}
	s := &Server{bc: bc}
	if err := s.publishSaved(ChunkCoord{}, []byte("{}")); err != nil {
		t.Fatalf("publishSaved: %v", err)
	}
	if bc.calls != publishAttempts || !bc.hadTime {
		t.Fatalf("calls=%d hadDeadline=%v", bc.calls, bc.hadTime)
	}
}

func TestPublishSavedGivesUp(t *testing.T) {
	bc := &flakyBroadcaster{failures: publishAttempts}
	s := &Server{bc: bc}
	if err := s.publishSaved(ChunkCoord{}, []byte("{}")); err == nil {
		t.Fatal("want error after all attempts fail")
	}
	if bc.calls != publishAttempts {
		t.Fatalf("calls=%d, want %d", bc.calls, publishAttempts)
	}
}
