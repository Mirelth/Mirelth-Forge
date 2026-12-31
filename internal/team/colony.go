package team

import (
	"context"
	"sync"
	"time"
)

// drainCoordinatorInbox polls and consumes direct messages addressed to the
// coordinator, appending them to this coordinator's inbox history for reports.
func (c *Coordinator) drainCoordinatorInbox() []BoardMessage {
	if c == nil || c.Board == nil {
		return nil
	}
	msgs := c.Board.PollInbox("coordinator")
	if len(msgs) > 0 {
		c.inboxMu.Lock()
		c.coordinatorInbox = append(c.coordinatorInbox, msgs...)
		c.inboxMu.Unlock()
	}
	return msgs
}

// LastCoordinatorInbox returns a copy of all coordinator inbox messages
// consumed during the most recent tracked RunTeam/RunDAG execution.
func (c *Coordinator) LastCoordinatorInbox() []BoardMessage {
	if c == nil {
		return nil
	}
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return append([]BoardMessage(nil), c.coordinatorInbox...)
}

// beginInboxTracking starts a background poller for coordinator messages for
// the duration of a RunTeam/RunDAG. Nested calls share the outer poller so
// messages are never reset or lost. The returned stop function must be called
// when the run finishes.
func (c *Coordinator) beginInboxTracking(ctx context.Context) func() {
	if c == nil || c.Board == nil {
		return func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.inboxMu.Lock()
	if c.inboxTracking {
		c.inboxMu.Unlock()
		return func() {}
	}
	c.inboxTracking = true
	c.coordinatorInbox = nil
	stop := make(chan struct{})
	done := make(chan struct{})
	c.inboxPollerStop = stop
	c.inboxPollerDone = done
	c.inboxMu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				c.drainCoordinatorInbox()
				return
			case <-ctx.Done():
				c.drainCoordinatorInbox()
				return
			case <-ticker.C:
				c.drainCoordinatorInbox()
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			c.drainCoordinatorInbox()
			c.inboxMu.Lock()
			c.inboxTracking = false
			c.inboxPollerStop = nil
			c.inboxPollerDone = nil
			c.inboxMu.Unlock()
		})
	}
}
