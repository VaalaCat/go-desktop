//go:build linux && !android

package vaapi

import (
	"bytes"
	"errors"
	"fmt"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/codec"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi/sys"
)

// av1Profiles lists the VA profiles that decode the 8-bit 4:2:0 AV1 streams
// this backend handles.
var av1Profiles = []int32{sys.ProfileAV1Profile0}

// av1Slot is what the backend keeps for one reference frame slot: the
// surface later frames predict from, the surface to show when the frame is
// output again with show_existing_frame (the same one unless film grain was
// applied), and the size of the frame.
type av1Slot struct {
	recon, display *surface
	width, height  int
}

// av1Picture is the frame being assembled from the OBUs of a temporal
// unit.
type av1Picture struct {
	h      *av1.Header
	slot   av1Slot
	tiles  int
	groups []*av1.TileGroup
}

// av1Decoder is the AV1 bitstream state of a decoder: the frame header
// parser's reference state, the surfaces of the reference slots and the
// frames waiting for Receive.
type av1Decoder struct {
	state      av1.State
	seqPayload []byte
	slots      [av1.NumRefFrames]av1Slot
	frames     []*codec.Frame

	picParam sys.DecPictureParameterBufferAV1
	tileBuf  []sys.SliceParameterBufferAV1
}

// av1SurfaceCount returns the number of surfaces the reference slots can
// hold besides the frame being decoded: one per slot, and a second one per
// slot for streams with film grain, whose shown pictures differ from the
// references.
func av1SurfaceCount(seq *av1.SequenceHeader) int {
	if seq.FilmGrainParamsPresent {
		return 2*av1.NumRefFrames + 1
	}
	return av1.NumRefFrames
}

// checkAV1Stream rejects sequences the backend does not handle.
func checkAV1Stream(seq *av1.SequenceHeader) error {
	switch {
	case seq.Profile != 0:
		return unsupported(codec.AV1, fmt.Sprintf("seq_profile %d is not supported; only the Main profile (4:2:0)", seq.Profile))
	case seq.MonoChrome:
		return unsupported(codec.AV1, "monochrome streams are not supported")
	case seq.BitDepth != 8:
		return unsupported(codec.AV1, fmt.Sprintf("%d-bit video is not supported; only 8-bit", seq.BitDepth))
	case seq.OperatingPointIdc>>8&(seq.OperatingPointIdc>>8-1) != 0:
		return unsupported(codec.AV1, "streams with several spatial layers are not supported")
	}
	return nil
}

// av1InOperatingPoint reports whether an OBU belongs to operating point 0,
// the one that is decoded (Section 7.1 drops the others).
func av1InOperatingPoint(seq *av1.SequenceHeader, o *av1.OBU) bool {
	if seq == nil || !o.HasExtension || seq.OperatingPointIdc == 0 {
		return true
	}
	idc := seq.OperatingPointIdc
	return idc>>o.TemporalID&1 != 0 && idc>>(o.SpatialID+8)&1 != 0
}

// A VA packet may contain multiple shown frames (for example a concatenation
// of low-overhead OBUs). Parse all headers/tiles against a private state first,
// reserve space for every output, and only then touch the native decoder.
// Never return ErrAgain after submitting a picture or mutating reference state.
type av1PacketPlan struct {
	state        av1.State
	seqPayload   []byte
	pictures     []*av1Picture
	shown        int
	waitKeyframe bool
}

const av1MaxPacketPictures = 32 // including non-displayed reference pictures

func (d *decoder) planAV1Packet(tu *av1.TemporalUnit) (*av1PacketPlan, error) {
	st := d.av1
	plan := &av1PacketPlan{state: st.state, seqPayload: st.seqPayload, waitKeyframe: d.waitKeyframe}
	// ParseTemporalUnit exposes the last sequence header. Different sequence
	// headers in one packet cannot be used transactionally with a single VA
	// surface pool. Reject them before any native work, rather than returning
	// a retryable error after a preceding picture has been consumed.
	var seenFrame bool
	for i := range tu.OBUs {
		o := &tu.OBUs[i]
		switch o.Type {
		case av1.OBUFrame, av1.OBUFrameHeader, av1.OBUTileGroup:
			seenFrame = true
		case av1.OBUSequenceHeader:
			if !bytes.Equal(o.Payload, tu.SequenceHeader.Payload) ||
				(seenFrame && !bytes.Equal(o.Payload, plan.seqPayload)) {
				return nil, fmt.Errorf("%w: AV1 packet changes sequence after a frame or contains different sequence headers", codec.ErrInvalidData)
			}
			if !bytes.Equal(o.Payload, plan.seqPayload) {
				plan.seqPayload = o.Payload
				plan.state.Seq = tu.Sequence
				plan.state.Reset()
				plan.waitKeyframe = true
			}
		}
	}
	if plan.state.Seq != nil {
		if e := checkAV1Stream(plan.state.Seq); e != nil {
			return nil, e
		}
	}
	// Skip non-random-access packets after startup, flush or a new sequence.
	// Any sequence header inside such a packet still becomes configuration.
	if plan.waitKeyframe && tu.HasFrame && !tu.Keyframe {
		return plan, nil
	}
	if plan.state.Seq == nil {
		return plan, nil
	}
	var pic *av1Picture
	for i := range tu.OBUs {
		o := &tu.OBUs[i]
		if !av1InOperatingPoint(plan.state.Seq, o) {
			continue
		}
		var groupData []byte
		switch o.Type {
		case av1.OBUFrameHeader, av1.OBUFrame:
			if pic != nil {
				if o.Type == av1.OBUFrame {
					return nil, fmt.Errorf("%w: a frame begins before the previous one has all its tiles", codec.ErrInvalidData)
				}
				continue // repeated frame header
			}
			if len(plan.pictures) >= av1MaxPacketPictures {
				return nil, fmt.Errorf("%w: too many AV1 pictures in one packet", codec.ErrInvalidData)
			}
			h, e := plan.state.ParseHeader(o.Payload, o.TemporalID, o.SpatialID)
			if e != nil {
				return nil, fmt.Errorf("%w: %v", codec.ErrInvalidData, e)
			}
			start := h.FrameType == av1.KeyFrame && h.ShowFrame && !h.ShowExistingFrame
			if plan.waitKeyframe && !start {
				return nil, fmt.Errorf("%w: AV1 restart requires leading shown key frame", codec.ErrInvalidData)
			}
			if h.ShowFrame || h.ShowExistingFrame {
				plan.shown++
				// A packet that cannot fit even an empty queue must never
				// demand retries forever.
				if plan.shown > outputSlack {
					return nil, fmt.Errorf("%w: AV1 packet exposes more than %d pictures", codec.ErrInvalidData, outputSlack)
				}
			}
			if h.ShowExistingFrame {
				plan.pictures = append(plan.pictures, &av1Picture{h: h})
				plan.state.Update(h)
				continue
			}
			pic = &av1Picture{h: h}
			plan.waitKeyframe = false
			if o.Type != av1.OBUFrame {
				continue
			}
			off := (h.HeaderBits + 7) / 8
			if off > len(o.Payload) {
				return nil, fmt.Errorf("%w: AV1 frame header extends beyond OBU", codec.ErrInvalidData)
			}
			groupData = o.Payload[off:]
		case av1.OBUTileGroup:
			if pic == nil {
				return nil, fmt.Errorf("%w: tile group without a frame header", codec.ErrInvalidData)
			}
			groupData = o.Payload
		case av1.OBUTileList:
			return nil, unsupported(codec.AV1, "large scale tile streams are not supported")
		default:
			continue
		}
		tg, e := pic.h.ParseTileGroup(groupData)
		if e != nil {
			return nil, fmt.Errorf("%w: %v", codec.ErrInvalidData, e)
		}
		if tg.Start != pic.tiles {
			return nil, fmt.Errorf("%w: tile group starts at tile %d, expected %d", codec.ErrInvalidData, tg.Start, pic.tiles)
		}
		pic.groups = append(pic.groups, tg)
		pic.tiles = tg.End + 1
		if pic.tiles < pic.h.NumTiles() {
			continue
		}
		plan.pictures = append(plan.pictures, pic)
		plan.state.Update(pic.h)
		pic = nil
	}
	if pic != nil {
		return nil, fmt.Errorf("%w: the temporal unit ends with %d of %d tiles of a frame", codec.ErrInvalidData, pic.tiles, pic.h.NumTiles())
	}
	// The sequence reset flag is reflected by plan's private parser state.
	// A configuration-only packet must retain that state without allocation.
	return plan, nil
}

func (d *decoder) av1NeedsSequence(seq *av1.SequenceHeader) bool {
	return d.seq == nil || d.seq.width != seq.MaxFrameWidth || d.seq.height != seq.MaxFrameHeight ||
		d.seq.maxRefs < av1SurfaceCount(seq) || d.seq.profile != sys.ProfileAV1Profile0
}

func (d *decoder) admitAV1Plan(plan *av1PacketPlan) error {
	if len(plan.pictures) == 0 {
		return nil
	}
	// Count delivered-but-not-released native pictures as well as queued
	// ones. This conservatively bounds native output holds, even when several
	// show_existing outputs reference the same surface.
	occupied := len(d.av1.frames)
	if d.nativeOutput {
		occupied = len(d.nativePending) + d.nativeLeases
	}
	if occupied > outputSlack-plan.shown || occupied >= outputSlack {
		return codec.ErrAgain
	}
	if d.av1NeedsSequence(plan.state.Seq) {
		if d.nativeLeases > 0 || len(d.nativePending) > 0 {
			return codec.ErrAgain
		}
		h := plan.pictures[0].h
		if h.ShowExistingFrame || h.FrameType != av1.KeyFrame || !h.ShowFrame {
			return fmt.Errorf("%w: new AV1 surface pool requires leading shown key frame", codec.ErrInvalidData)
		}
	}
	return nil
}

// sendAV1 decodes a packet under d.mu. ErrAgain is strictly pre-submission.
func (d *decoder) sendAV1(p codec.Packet) error {
	st := d.av1
	tu, e := av1.ParseTemporalUnit(p.Data, st.state.Seq)
	if e != nil {
		return fmt.Errorf("%w: %v", codec.ErrInvalidData, e)
	}
	plan, e := d.planAV1Packet(tu)
	if e != nil {
		return e
	}
	if e = d.admitAV1Plan(plan); e != nil {
		return e
	}
	if len(plan.pictures) == 0 {
		st.setAV1PlanState(plan)
		d.waitKeyframe = plan.waitKeyframe
		return nil
	}
	seq := plan.state.Seq
	if d.av1NeedsSequence(seq) {
		// The entire packet was admitted before this call; no pending old
		// native surfaces can be encountered after a partial submission.
		if e = d.setupSequence(av1Profiles, seq.MaxFrameWidth, seq.MaxFrameHeight, av1SurfaceCount(seq),
			fmt.Sprintf("seq_profile %d", seq.Profile)); e != nil {
			if !errors.Is(e, codec.ErrAgain) {
				d.waitKeyframe = true
			}
			return e
		}
		st.slots = [av1.NumRefFrames]av1Slot{}
	}
	st.state.Seq = seq
	for _, pic := range plan.pictures {
		h := pic.h
		if h.ShowExistingFrame {
			e = d.showExistingAV1(h, p.PTS)
		} else if e = d.beginAV1Picture(pic); e == nil {
			e = d.finishAV1Picture(pic, p.PTS)
		}
		if e != nil {
			// Native failure after admission may have changed reference
			// surfaces; it must not advertise an unconsumed/retryable packet.
			d.waitKeyframe = true
			st.state.Reset()
			if errors.Is(e, codec.ErrAgain) {
				return &codec.BackendError{Backend: Name, Op: "decode AV1 packet", Message: "unexpected post-admission backpressure"}
			}
			return e
		}
	}
	st.setAV1PlanState(plan)
	d.waitKeyframe = plan.waitKeyframe
	return nil
}

func (st *av1Decoder) setAV1PlanState(plan *av1PacketPlan) {
	if !bytes.Equal(st.seqPayload, plan.seqPayload) {
		st.seqPayload = bytes.Clone(plan.seqPayload)
	}
	st.state = plan.state
}

// beginAV1Picture selects surfaces after the plan has reserved output
// capacity and established the sequence. It cannot return ErrAgain.
func (d *decoder) beginAV1Picture(pic *av1Picture) error {
	st := d.av1
	h := pic.h
	if h.UpscaledWidth > d.seq.width || h.FrameHeight > d.seq.height {
		return fmt.Errorf("%w: frame of %dx%d in a %dx%d sequence", codec.ErrInvalidData, h.UpscaledWidth, h.FrameHeight, d.seq.width, d.seq.height)
	}
	start := h.FrameType == av1.KeyFrame && h.ShowFrame
	if !start {
		for i, slot := range st.slots {
			if slot.recon == nil {
				return fmt.Errorf("%w: reference slot %d is empty", codec.ErrInvalidData, i)
			}
		}
	}
	pic.slot = av1Slot{width: h.UpscaledWidth, height: h.FrameHeight}
	pic.slot.recon = d.freeSurface()
	if pic.slot.recon == nil {
		return &codec.BackendError{Backend: Name, Op: "decode", Message: "every surface is held by a reference frame"}
	}
	pic.slot.display = pic.slot.recon
	if h.FilmGrain.ApplyGrain {
		pic.slot.recon.inDPB = true
		pic.slot.display = d.freeSurface()
		pic.slot.recon.inDPB = false
		if pic.slot.display == nil {
			return &codec.BackendError{Backend: Name, Op: "decode", Message: "every surface is held by a reference frame"}
		}
	}
	return nil
}

// finishAV1Picture submits a frame whose tile groups are complete, updates
// the reference slots and queues the frame when it is shown.
func (d *decoder) finishAV1Picture(pic *av1Picture, pts int64) error {
	st := d.av1
	h := pic.h
	d.bufIDs = d.bufIDs[:0]
	defer d.destroyBuffers()

	var refs [av1.NumRefFrames]uint32
	for i, slot := range st.slots {
		refs[i] = sys.InvalidSurface
		if slot.recon != nil {
			refs[i] = slot.recon.id
		}
	}
	fillAV1PictureParameters(&st.picParam, st.state.Seq, h, pic.slot.recon.id, pic.slot.display.id, &refs)
	if err := d.createBuffer(sys.PictureParameterBufferType, int(unsafe.Sizeof(st.picParam)), unsafe.Pointer(&st.picParam)); err != nil {
		return err
	}
	st.tileBuf = st.tileBuf[:0]
	for _, tg := range pic.groups {
		st.tileBuf = appendAV1TileParameters(st.tileBuf, tg)
	}
	next := 0
	for _, tg := range pic.groups {
		// One parameter buffer with an element per tile, then the data
		// the tiles' offsets count into.
		params := st.tileBuf[next : next+len(tg.Tiles)]
		next += len(tg.Tiles)
		var id uint32
		if s := sys.CreateBuffer(d.dpy.dpy, d.seq.context, sys.SliceParameterBufferType, uint32(unsafe.Sizeof(params[0])),
			uint32(len(params)), unsafe.Pointer(&params[0]), &id); s != sys.StatusSuccess {
			return vaError("vaCreateBuffer", s)
		}
		d.bufIDs = append(d.bufIDs, id)
		if err := d.createBuffer(sys.SliceDataBufferType, len(tg.Data), unsafe.Pointer(&tg.Data[0])); err != nil {
			return err
		}
	}
	// The render target is the reference picture; the picture to show is
	// named in the parameters (ffmpeg's VA-API decoder does the same).
	if err := d.renderBuffers(pic.slot.recon); err != nil {
		return err
	}

	for i := range st.slots {
		if h.RefreshFrameFlags>>uint(i)&1 != 0 {
			st.slots[i] = pic.slot
		}
	}
	st.markSurfaces(d.seq)
	if !h.ShowFrame {
		return nil
	}
	return d.outputAV1(pic.slot, pts)
}

// showExistingAV1 outputs the frame in a reference slot again. A key frame
// shown this way restarts the stream: it takes over every slot.
func (d *decoder) showExistingAV1(h *av1.Header, pts int64) error {
	st := d.av1
	slot := st.slots[h.FrameToShowMapIdx]
	if d.seq == nil || slot.display == nil {
		return fmt.Errorf("%w: show_existing_frame names the empty slot %d", codec.ErrInvalidData, h.FrameToShowMapIdx)
	}
	if h.RefreshFrameFlags != 0 {
		for i := range st.slots {
			st.slots[i] = slot
		}
		st.markSurfaces(d.seq)
	}
	return d.outputAV1(slot, pts)
}

// markSurfaces records which surfaces the reference slots hold, so that
// freeSurface hands out the others.
func (st *av1Decoder) markSurfaces(seq *sequence) {
	for _, s := range seq.surfaces {
		s.inDPB = false
	}
	for _, slot := range st.slots {
		if slot.recon != nil {
			slot.recon.inDPB = true
			slot.display.inDPB = true
		}
	}
}

// outputAV1 copies the shown picture of a slot to CPU memory at once: the
// surface stays with the reference slots and may be shown again, so it
// cannot wait for Receive the way H.264 and HEVC pictures do.
func (d *decoder) outputAV1(slot av1Slot, pts int64) error {
	s := slot.display
	if d.nativeOutput {
		// AV1 show-existing may output the same surface several times. Snapshot
		// its visible metadata and hold a reference for each queued picture.
		if len(d.nativePending)+d.nativeLeases >= outputSlack {
			return &codec.BackendError{Backend: Name, Op: "decode AV1", Message: "native output exceeded admitted capacity"}
		}
		s.nativeRefs++
		d.nativePending = append(d.nativePending, nativeOutput{s: s, width: slot.width, height: slot.height, pts: pts})
		return nil
	}
	s.pts = pts
	s.order = codec.Order{}
	s.cropX, s.cropY, s.width, s.height = 0, 0, slot.width, slot.height
	s.codedW, s.codedH = d.seq.width, d.seq.height
	f, err := d.copySurface(s)
	if err != nil {
		return err
	}
	if len(d.av1.frames) >= outputSlack {
		f.Release()
		return &codec.BackendError{Backend: Name, Op: "decode AV1", Message: "CPU output exceeded admitted capacity"}
	}
	d.av1.frames = append(d.av1.frames, f)
	return nil
}
