package webcodec

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/media"
	"testing"
)

func TestTimestampRoundTrip(t *testing.T) {
	for _, v := range []int64{-90001, -1, 0, 1, 90001, 100000000000} {
		us, e := micros(v, 90000)
		if e != nil {
			t.Fatal(e)
		}
		ts, e := ticks(us, 90000)
		if e != nil || ts != v {
			t.Fatal(v, ts, e)
		}
	}
	if _, e := micros(1, 2000000); e == nil {
		t.Fatal("unrepresentable sub-microsecond timestamp")
	}
	if _, e := micros(1<<53, 90000); e == nil {
		t.Fatal("unsafe integer")
	}
}
func TestConfigurationInjection(t *testing.T) {
	setup := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2}
	key := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x65, 3}
	want := append(append(append([]byte(nil), key[:6]...), setup...), key[6:]...)
	got, e := injectConfig(media.H264, setup, key, 1024)
	if e != nil || !bytes.Equal(got, want) {
		t.Fatal(got, e)
	}
	// In-band complete headers take priority; never repeat the delimiter.
	got, e = injectConfig(media.H264, setup, want, 1024)
	if e != nil || !bytes.Equal(got, want) {
		t.Fatal(got, e)
	}
	if _, e = injectConfig(media.H264, setup, key, len(key)); e == nil {
		t.Fatal("combined bound")
	}
	if e = validateConfiguration(media.H264, key); e == nil {
		t.Fatal("display data accepted as config")
	}
	if e = validateConfiguration(media.VP9, setup); e == nil {
		t.Fatal("VP9 configuration accepted")
	}
	av1Setup := []byte{0x12, 0, 0x0a, 1, 0x33}
	av1Key := []byte{0x12, 0, 0x32, 1, 0x44}
	av1Want := []byte{0x12, 0, 0x0a, 1, 0x33, 0x32, 1, 0x44}
	got, e = injectConfig(media.AV1, av1Setup, av1Key, 1024)
	if e != nil || !bytes.Equal(got, av1Want) {
		t.Fatal(got, e)
	}
	if e = validateConfiguration(media.AV1, []byte{0x0a, 0xff}); e == nil {
		t.Fatal("truncated OBU")
	}
}
func TestOptionsCopy(t *testing.T) {
	m := map[media.Codec]string{media.VP8: "vp8"}
	p, e := New(Options{CodecStrings: m, HardwareAcceleration: "prefer-hardware"})
	if e != nil {
		t.Fatal(e)
	}
	m[media.VP8] = "other"
	if p.codecs[media.VP8] != "vp8" {
		t.Fatal("config alias")
	}
	if _, e = New(Options{HardwareAcceleration: "guaranteed"}); e == nil {
		t.Fatal("invalid hint")
	}
}
