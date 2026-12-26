package hwcodec

import (
	"errors"
	"fmt"
	"image"
)

// Bound retained private NV12 snapshots by both frame count and approximate
// image bytes. Driver-internal storage is separate from this SDK bound.
const mfMaxQueuedEncodes = 16
const mfMaxQueuedTextureBytes = 256 << 20

type mfEncodeItem struct {
	timestamp, pts int64
	reset          bool
	release        func()
}

type mfEncodeQueue struct {
	items    [mfMaxQueuedEncodes]mfEncodeItem
	n, limit int
}

func newMFEncodeQueue(size image.Point) mfEncodeQueue {
	bytes := int64(size.X) * int64(size.Y) * 3 / 2
	limit := mfMaxQueuedEncodes
	if bytes > 0 {
		limit = int(min(int64(limit), max(int64(1), mfMaxQueuedTextureBytes/bytes)))
	}
	return mfEncodeQueue{limit: limit}
}
func (q *mfEncodeQueue) Full() bool { return q.n >= q.limit }
func (q *mfEncodeQueue) Len() int   { return q.n }
func (q *mfEncodeQueue) match(timestamp int64) (int, error) {
	for i := 0; i < q.n; i++ {
		if q.items[i].timestamp == timestamp {
			return i, nil
		}
	}
	return -1, fmt.Errorf("hwcodec: unmatched AV1 encoder output timestamp %d (%d pending)", timestamp, q.n)
}
func (q *mfEncodeQueue) accept(item mfEncodeItem) error {
	if q.Full() {
		return errors.New("hwcodec: native encoder queue full")
	}
	for i := 0; i < q.n; i++ {
		if q.items[i].timestamp == item.timestamp {
			return errors.New("hwcodec: duplicate encoder input timestamp")
		}
	}
	q.items[q.n] = item
	q.n++
	return nil
}
func (q *mfEncodeQueue) remove(i int) {
	if i < 0 || i >= q.n {
		return
	}
	if release := q.items[i].release; release != nil {
		release()
	}
	copy(q.items[i:q.n-1], q.items[i+1:q.n])
	q.n--
	q.items[q.n] = mfEncodeItem{}
}
func (q *mfEncodeQueue) clear() {
	for q.n > 0 {
		q.remove(q.n - 1)
	}
}
