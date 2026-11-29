package alert

import (
	"context"
	"errors"
	"sync"
)

// Multi fans one notification out to every configured sender. Senders run
// concurrently so a slow channel cannot delay the others, and one failing
// channel does not stop delivery to the rest: the joined error is returned for
// logging while every sender has still been attempted.
type Multi []Sender

// Notify implements Sender. A nil entry is skipped; an empty Multi is a no-op.
func (m Multi) Notify(ctx context.Context, title, message string, priority int) error {
	if len(m) == 0 {
		return nil
	}
	errs := make([]error, len(m))
	var wg sync.WaitGroup
	for i, s := range m {
		if s == nil {
			continue
		}
		wg.Add(1)
		go func(i int, s Sender) {
			defer wg.Done()
			errs[i] = s.Notify(ctx, title, message, priority)
		}(i, s)
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return nil
}
