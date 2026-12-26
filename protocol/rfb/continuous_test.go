package rfb

import "testing"

func TestContinuousUpdatesPushAndFallback(t *testing.T) {
	orig := picture(90, 80)
	s := connectTest(t, orig, ClientConfig{AllowNone: true, ContinuousUpdates: true}, ServerConfig{AllowNone: true}, true)
	assertPixels(t, orig, request(t, s.c, orig.Bounds(), false).Buffer)
	supported, active := s.c.ContinuousUpdates()
	if !supported || !active {
		t.Fatalf("continuous unsupported %v %v", supported, active)
	}
	for i := 0; i < 5; i++ {
		next := orig.Clone()
		next.Pix[i*4] ^= 255
		if err := s.d.Publish(next); err != nil {
			t.Fatal(err)
		}
		u, e := s.c.ReadUpdate()
		if e != nil {
			t.Fatal(e)
		}
		assertPixels(t, next, u.Buffer)
	}
	if e := s.c.SetContinuousUpdates(false, orig.Bounds()); e != nil {
		t.Fatal(e)
	}
	if e := s.d.Publish(orig); e != nil {
		t.Fatal(e)
	}
	assertPixels(t, orig, request(t, s.c, orig.Bounds(), false).Buffer)
	if _, active := s.c.ContinuousUpdates(); active {
		t.Fatal("disable not acknowledged")
	}
	q := connectTest(t, orig, ClientConfig{AllowNone: true, ContinuousUpdates: true}, ServerConfig{AllowNone: true, DisableContinuousUpdates: true}, true)
	assertPixels(t, orig, request(t, q.c, orig.Bounds(), false).Buffer)
	if support, active := q.c.ContinuousUpdates(); support || active {
		t.Fatal("false negotiation")
	}
	next := orig.Clone()
	next.Pix[0] ^= 255
	q.d.Publish(next)
	assertPixels(t, next, request(t, q.c, next.Bounds(), true).Buffer)
}
