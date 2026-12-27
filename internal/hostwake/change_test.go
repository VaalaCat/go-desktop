package hostwake

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestChangeCoalescesAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New()
		started, unblock := make(chan struct{}, 3), make(chan struct{})
		c.OnChange(func() {
			started <- struct{}{}
			<-unblock
		})
		<-started
		for range 100 {
			Signal(c.Wake())
		}
		close(unblock)
		<-started
		synctest.Wait()
		time.Sleep(time.Second)
		if len(started) != 0 {
			t.Fatal("coalesced callback ran again while idle")
		}
		c.OnChange(nil)
		synctest.Wait()
		c.mu.Lock()
		running, retained := c.running, c.fn != nil
		c.mu.Unlock()
		if running || retained {
			t.Fatal("unregister left a running callback loop or reference")
		}
		Signal(c.Wake())
		time.Sleep(time.Second)
		if len(started) != 0 {
			t.Fatal("unregistered callback invoked")
		}
		c.OnChange(func() { c.Close(); started <- struct{}{} })
		<-started
		Signal(c.Wake())
		c.OnChange(func() { t.Error("registered after close") })
		synctest.Wait()
		c.mu.Lock()
		running, retained = c.running, c.fn != nil
		c.mu.Unlock()
		if running || retained {
			t.Fatal("close left a running callback loop or reference")
		}
	})
}

func TestChangePublishesTerminalNotificationAfterInFlightCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New()
		started, unblock := make(chan struct{}, 2), make(chan struct{})
		c.OnChange(func() { started <- struct{}{}; <-unblock })
		<-started
		c.Finish()
		c.Finish()
		close(unblock)
		<-started
		synctest.Wait()
		Signal(c.Wake())
		time.Sleep(time.Second)
		if len(started) != 0 {
			t.Fatal("got another callback after final notification")
		}
	})
}
