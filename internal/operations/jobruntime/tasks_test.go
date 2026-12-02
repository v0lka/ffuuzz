package jobruntime

import (
	"context"
	"errors"
	"testing"
)

// Late work stays canceled until every concurrent stop has released its fence.
func TestStopFenceCancelsLateWorkAndReopensAfterLastStop(t *testing.T) {
	tasks := NewTaskSet()
	defer func() { _ = tasks.Close(context.Background()) }()
	_, first := tasks.InterruptWhile("campaign_edit:fixture")
	_, last := tasks.InterruptWhile("campaign_edit:fixture")
	defer first()
	defer last()
	for _, release := range []func(){func() {}, first} {
		release()
		ctx, finish, err := tasks.BeginInterruptible(context.Background(), "campaign_edit:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("late work escaped pending stop")
		}
		finish()
	}
	last()
	ctx, finish, err := tasks.BeginInterruptible(context.Background(), "campaign_edit:fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if ctx.Err() != nil || len(tasks.interrupting) != 0 {
		t.Fatal("completed stops left the resource fenced", ctx.Err())
	}
}
