// Package rtsp is an optional H.264 RTSP ingest adapter. It reassembles
// RTP access units, outputs media.Sample without transcoding, and accepts
// a caller-owned DialContext for interleaved TCP. It is not an ONVIF or NVR UI.
package rtsp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	ch264 "github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

var ErrBackpressure = errors.New("rtsp: access unit queue full; reconnect at next random access point")

type Options struct {
	DialContext    func(context.Context, string, string) (net.Conn, error)
	TLSConfig      *tls.Config
	Timeout        time.Duration
	QueueDepth     int
	MaxSampleBytes int
}
type Reader struct {
	client *gortsplib.Client
	next   chan media.Sample
	done   chan struct{}
	mu     sync.Mutex
	err    error
	once   sync.Once
	stop   func() bool
	max    int
	lost   atomic.Bool
}

func Open(ctx context.Context, url string, o Options) (*Reader, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	u, e := base.ParseURL(url)
	if e != nil {
		return nil, e
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Second
	}
	if o.QueueDepth == 0 {
		o.QueueDepth = 16
	}
	if o.QueueDepth < 1 || o.QueueDepth > 128 {
		return nil, fmt.Errorf("rtsp: invalid queue depth")
	}
	if o.MaxSampleBytes == 0 {
		o.MaxSampleBytes = 16 << 20
	}
	if o.MaxSampleBytes < 1 || o.MaxSampleBytes > 16<<20 || int64(o.MaxSampleBytes)*int64(o.QueueDepth) > 256<<20 {
		return nil, fmt.Errorf("rtsp: invalid sample size")
	}
	protocol := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &protocol, DialContext: o.DialContext, TLSConfig: o.TLSConfig, ReadTimeout: o.Timeout, WriteTimeout: o.Timeout}
	r := &Reader{client: c, next: make(chan media.Sample, o.QueueDepth), done: make(chan struct{}), max: o.MaxSampleBytes}
	c.OnPacketsLost = func(uint64) { r.lost.Store(true) }
	c.OnDecodeError = func(error) { r.lost.Store(true) }
	if e = c.Start(); e != nil {
		return nil, e
	}
	r.stop = context.AfterFunc(ctx, func() { r.fail(ctx.Err()) })
	success := false
	defer func() {
		if !success {
			r.Close()
		}
	}()
	desc, _, e := c.Describe(u)
	if e != nil {
		return nil, e
	}
	var f *format.H264
	m := desc.FindFormat(&f)
	if m == nil {
		return nil, fmt.Errorf("rtsp: no H264 video track")
	}
	rtpDecoder, e := f.CreateDecoder()
	if e != nil {
		return nil, e
	}
	sps, pps := bytes.Clone(f.SPS), bytes.Clone(f.PPS)
	synced := false
	discontinuity := true
	if _, e = c.Setup(desc.BaseURL, m, 0, 0); e != nil {
		return nil, e
	}
	c.OnPacketRTP(m, f, func(pkt *rtp.Packet) {
		select {
		case <-r.done:
			return
		default:
		}
		if r.lost.Swap(false) {
			synced = false
			discontinuity = true
		}
		pts, ok := c.PacketPTS(m, pkt)
		if !ok {
			return
		}
		au, ts, e := rtpDecoder.Decode2(pkt)
		if e != nil {
			if !errors.Is(e, rtph264.ErrMorePacketsNeeded) {
				synced = false
				discontinuity = true
			}
			return
		}
		pts += int64(int32(ts - pkt.Timestamp))
		random := false
		var nalus [][]byte
		for _, n := range au {
			if len(n) == 0 {
				synced = false
				discontinuity = true
				return
			}
			switch n[0] & 31 {
			case 7:
				sps = bytes.Clone(n)
			case 8:
				pps = bytes.Clone(n)
			case 5:
				random = true
				nalus = append(nalus, n)
			default:
				nalus = append(nalus, n)
			}
		}
		if len(nalus) == 0 {
			return
		}
		if random {
			if len(sps) == 0 || len(pps) == 0 {
				synced = false
				return
			}
			nalus = append([][]byte{sps, pps}, nalus...)
			synced = true
		}
		if !synced {
			return
		}
		size := 0
		for _, n := range nalus {
			size += len(n) + 4
			if size > r.max {
				r.fail(fmt.Errorf("rtsp: access unit exceeds limit"))
				return
			}
		}
		data, e := ch264.AnnexB(nalus).Marshal()
		if e != nil {
			r.fail(e)
			return
		}
		sample := media.Sample{TrackID: 1, Codec: media.H264, Data: data, PTS: pts, TimeScale: 90000, Keyframe: random, Discontinuity: discontinuity}
		discontinuity = false
		select {
		case r.next <- sample:
		default:
			r.fail(ErrBackpressure)
		}
	})
	if _, e = c.Play(nil); e != nil {
		return nil, e
	}
	success = true
	go func() { e := c.Wait(); r.fail(e) }()
	return r, nil
}
func (r *Reader) fail(e error) {
	r.once.Do(func() { r.mu.Lock(); r.err = e; r.mu.Unlock(); close(r.done); go r.client.Close() })
}
func (r *Reader) Close() error {
	if r.stop != nil {
		r.stop()
	}
	r.fail(io.EOF)
	r.client.Close()
	return nil
}
func (r *Reader) Next(ctx context.Context) (media.Sample, error) {
	select {
	case <-r.done:
		r.mu.Lock()
		e := r.err
		r.mu.Unlock()
		if e == nil {
			e = io.EOF
		}
		return media.Sample{}, e
	default:
	}
	select {
	case <-ctx.Done():
		return media.Sample{}, ctx.Err()
	case <-r.done:
		r.mu.Lock()
		e := r.err
		r.mu.Unlock()
		if e == nil {
			e = io.EOF
		}
		return media.Sample{}, e
	case a := <-r.next:
		return a, nil
	}
}

var _ media.Reader = (*Reader)(nil)
