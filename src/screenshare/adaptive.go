package screenshare

import (
	"encoding/binary"
	"errors"
	"math"
	"time"
)

type profile struct {
	width, height, fps, bitrate int
}

var profiles = [...]profile{
	{640, 360, 5, 250},
	{854, 480, 10, 500},
	{1280, 720, 15, 1200},
	{1280, 720, 20, 2000},
	{1920, 1080, 20, 3500},
}

const configSize = 5

type quality struct{ index, kbps int }

func (q quality) marshal() []byte {
	p := make([]byte, configSize)
	p[0] = byte(q.index)
	binary.BigEndian.PutUint32(p[1:], uint32(q.kbps))
	return p
}

func decodeQuality(p []byte) (quality, error) {
	q := quality{int(p[0]), int(binary.BigEndian.Uint32(p[1:]))}
	if q.index >= len(profiles) || q.kbps < 150 || q.kbps > profiles[q.index].bitrate {
		return quality{}, errors.New("invalid screen encoder profile")
	}
	return q, nil
}

const feedbackSize = 24

type sample struct {
	kbps, playerFPS100, queued, ageMS, deliveryLagMS, lastVideoSeq uint32
}

func (s sample) marshal() []byte {
	p := make([]byte, feedbackSize)
	for i, value := range [...]uint32{s.kbps, s.playerFPS100, s.queued, s.ageMS, s.deliveryLagMS, s.lastVideoSeq} {
		binary.BigEndian.PutUint32(p[i*4:], value)
	}
	return p
}

func decodeSample(p []byte) sample {
	return sample{binary.BigEndian.Uint32(p), binary.BigEndian.Uint32(p[4:]),
		binary.BigEndian.Uint32(p[8:]), binary.BigEndian.Uint32(p[12:]),
		binary.BigEndian.Uint32(p[16:]), binary.BigEndian.Uint32(p[20:])}
}

type controller struct {
	current     quality
	estimate    float64
	bad, stable int
	changed     time.Time
}

func (c *controller) lower(now time.Time) bool {
	q := c.current
	// Lower the bitrate within the current profile before lowering the frame rate
	// or resolution. Each update is a new encoder generation.
	floor := profiles[q.index].bitrate * 60 / 100
	next := max(150, int(float64(q.kbps)*0.70))
	if c.estimate > 0 {
		next = min(next, max(150, int(c.estimate*0.70)))
	}
	if next < floor && q.index > 0 {
		q.index--
		q.kbps = min(profiles[q.index].bitrate, max(profiles[q.index].bitrate*60/100, next))
	} else {
		q.kbps = max(floor, next)
	}
	return c.change(q, now)
}

func (c *controller) change(q quality, now time.Time) bool {
	c.bad, c.stable = 0, 0
	if q == c.current {
		return false
	}
	c.current, c.changed = q, now
	return true
}

func (c *controller) observe(s sample, queueAge, unacknowledged time.Duration, now time.Time) bool {
	if c.estimate == 0 {
		c.estimate = float64(s.kbps)
	} else {
		c.estimate = 0.3*float64(s.kbps) + 0.7*c.estimate
	}
	if queueAge > 500*time.Millisecond || unacknowledged > 1500*time.Millisecond ||
		s.ageMS > 600 || s.deliveryLagMS > 900 {
		c.bad++
		c.stable = 0
		if c.bad >= 2 && now.Sub(c.changed) >= 4*time.Second {
			return c.lower(now)
		}
		return false
	}
	c.bad = 0
	if s.playerFPS100 < uint32(profiles[c.current.index].fps*75) || s.queued > 2 ||
		unacknowledged > 1100*time.Millisecond || s.deliveryLagMS > 300 {
		c.stable = 0
		return false
	}
	c.stable++
	if c.stable < 8 || now.Sub(c.changed) < 10*time.Second {
		return false
	}
	q := c.current
	if q.kbps < profiles[q.index].bitrate {
		q.kbps = min(profiles[q.index].bitrate, q.kbps+int(math.Max(100, float64(q.kbps)*0.15)))
	} else if q.index+1 < len(profiles) {
		q.index++
		q.kbps = max(q.kbps+100, profiles[q.index].bitrate*60/100)
	}
	return c.change(q, now)
}
