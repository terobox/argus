package alert

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type funcSender func(context.Context, string, string, int) error

func (f funcSender) Notify(ctx context.Context, title, message string, priority int) error {
	return f(ctx, title, message, priority)
}

func TestMultiFansOut(t *testing.T) {
	var mu sync.Mutex
	var got []string
	record := func(ctx context.Context, title, message string, priority int) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, title)
		return nil
	}

	m := Multi{funcSender(record), nil, funcSender(record)}
	if err := m.Notify(context.Background(), "t", "m", PriorityHigh); err != nil {
		t.Fatalf("notify: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "t" || got[1] != "t" {
		t.Fatalf("delivered = %v, want two", got)
	}
}

func TestMultiKeepsDeliveringAfterFailure(t *testing.T) {
	var delivered bool
	m := Multi{
		funcSender(func(context.Context, string, string, int) error { return errors.New("ntfy down") }),
		funcSender(func(context.Context, string, string, int) error {
			delivered = true
			return nil
		}),
	}
	if err := m.Notify(context.Background(), "t", "m", PriorityHigh); err == nil {
		t.Fatal("expected the failing sender's error")
	}
	if !delivered {
		t.Fatal("healthy sender was not called")
	}
}

func TestMultiEmpty(t *testing.T) {
	if err := (Multi{}).Notify(context.Background(), "t", "m", PriorityHigh); err != nil {
		t.Fatalf("empty Multi = %v, want nil", err)
	}
}
