package screenshare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/schollz/croc/v11/src/codephrase"
)

type Options struct {
	Address, Password string
	Status            io.Writer
}

func (o Options) print(format string, args ...any) {
	if o.Status != nil {
		fmt.Fprintf(o.Status, format+"\n", args...)
	}
}

func (o Options) validate() error {
	host, port, err := net.SplitHostPort(o.Address)
	if err != nil || host == "" || port == "" {
		return errors.New("specify the Croc relay as host:port (IPv6: [address]:port)")
	}
	return nil
}

func Send(ctx context.Context, options Options, screen int, fixed bool) error {
	if err := options.validate(); err != nil {
		return err
	}
	if screen != 1 {
		return errors.New("only --screen 1 (primary display) is supported")
	}
	if _, err := captureInput(quality{2, 1200}); err != nil {
		return err
	}
	ffmpeg, err := findTool("ffmpeg")
	if err != nil {
		return err
	}
	if err := checkEncoder(ctx, ffmpeg); err != nil {
		return err
	}
	return share(ctx, options, ffmpeg, captureInput, fixed)
}

func share(ctx context.Context, options Options, ffmpeg string, input func(quality) ([]string, error), fixed bool) error {
	code, err := codephrase.GenerateSSH()
	if err != nil {
		return err
	}
	options.print("Connecting to Croc relay %s", options.Address)
	t, err := connect(ctx, options.Address, options.Password, code, true, func() {
		options.print("Relay ready. Give this private receive code to your viewer within 3 minutes.")
		options.print("%s", code)
	})
	if err != nil {
		return err
	}
	return runSender(ctx, t, options, ffmpeg, input, fixed)
}

func Receive(ctx context.Context, options Options, codeInput func() (string, error)) error {
	if err := options.validate(); err != nil {
		return err
	}
	ffplay, err := findTool("ffplay")
	if err != nil {
		return err
	}
	code, err := codeInput()
	if err != nil {
		return err
	}
	return watch(ctx, options, code, ffplay)
}

func watch(ctx context.Context, options Options, code, ffplay string) error {
	options.print("Connecting to Croc relay %s", options.Address)
	t, err := connect(ctx, options.Address, options.Password, code, false, func() {
		options.print("Relay ready. Authenticating screen sender")
	})
	if err != nil {
		return err
	}
	return runReceiver(ctx, t, options, func(ctx context.Context, q quality, queue *frameQueue, consumed func(frame)) (*mediaProcess, error) {
		return startPlayer(ctx, ffplay, q, queue, consumed)
	})
}

type incoming struct {
	records chan packet
	err     chan error
	done    chan struct{}
}

func readRecords(ctx context.Context, t streamLink) incoming {
	r := incoming{make(chan packet, 1), make(chan error, 1), make(chan struct{})}
	go func() {
		defer close(r.done)
		for {
			p, err := t.read(12 * time.Second)
			if err != nil {
				r.err <- err
				return
			}
			select {
			case <-ctx.Done():
				return
			case r.records <- p:
			}
			if p.kind == streamStop || p.kind == streamError {
				return
			}
		}
	}()
	return r
}

func endSession(ctx context.Context, t streamLink, r incoming, cancel context.CancelFunc, err error) {
	defer func() {
		cancel()
		t.close()
		<-r.done
	}()
	if ctx.Err() != nil {
		_ = t.send(packet{kind: streamStop})
	} else if err != nil {
		_ = t.send(packet{kind: streamError, payload: []byte("peer stopped after a screen transport or media error; check its terminal")})
	}
}

type delivery struct {
	seq uint32
	at  time.Time
}

// A fixed history measures the age of the oldest video record the viewer has
// not reported receiving. It uses only the sender's local monotonic clock.
type deliveryWindow struct {
	records    [512]delivery
	begin, end uint64
	lastAck    uint32
}

func (w *deliveryWindow) sent(seq uint64, now time.Time) {
	if w.end-w.begin == uint64(len(w.records)) {
		w.begin++
	}
	w.records[w.end%uint64(len(w.records))] = delivery{uint32(seq), now}
	w.end++
}

func (w *deliveryWindow) ack(seq uint32) {
	w.lastAck = seq
	for w.begin != w.end && w.records[w.begin%uint64(len(w.records))].seq <= seq {
		w.begin++
	}
}

func (w *deliveryWindow) age(now time.Time) time.Duration {
	if w.begin == w.end {
		return 0
	}
	return now.Sub(w.records[w.begin%uint64(len(w.records))].at)
}

func runSender(parent context.Context, t streamLink, options Options, ffmpeg string, input func(quality) ([]string, error), fixed bool) (err error) {
	ctx, cancel := context.WithCancel(parent)
	in := readRecords(ctx, t)
	defer func() { endSession(ctx, t, in, cancel, err) }()
	options.print("Authenticated via Croc. Starting screen capture")
	started := time.Now()
	control := controller{current: quality{2, profiles[2].bitrate}, changed: started}
	var generation uint32
	var queue *frameQueue
	var encoder *mediaProcess
	var awaitingIDR bool
	var window deliveryWindow
	var lastReset time.Time
	var lastReport time.Time
	var lateReports int
	var lastFeedback time.Time
	var intervalBytes uint64
	var reportStart = started

	defer func() {
		if encoder != nil {
			encoder.stop()
		}
	}()
	restart := func() error {
		if encoder != nil {
			encoder.stop()
			encoder = nil
		}
		if generation != 0 {
			if err := t.send(packet{kind: configSwitch, generation: generation + 1}); err != nil {
				return err
			}
		}
		generation++
		window = deliveryWindow{lastAck: window.lastAck}
		awaitingIDR = true
		lastReset = time.Now()
		lateReports = 0
		lastFeedback = lastReset
		size := profiles[control.current.index]
		options.print("Generation %d / P%d: %dx%d at %d FPS, target %d kbps; buffering",
			generation, control.current.index, size.width, size.height, size.fps, control.current.kbps)
		if err := t.send(packet{kind: videoConfig, generation: generation, payload: control.current.marshal()}); err != nil {
			return err
		}
		args, err := input(control.current)
		if err != nil {
			return err
		}
		queue = newQueue(24, 1200*time.Millisecond)
		encoder, err = startEncoder(ctx, ffmpeg, encodeArgs(args, control.current), queue)
		return err
	}
	if err := restart(); err != nil {
		return err
	}
	handle := func(p packet) (bool, error) {
		switch p.kind {
		case streamStop:
			options.print("Viewer stopped")
			return true, nil
		case streamError:
			return true, errors.New("viewer reported a screen error; check viewer terminal")
		case requestIDR, feedback:
			if p.generation > generation {
				return true, errors.New("viewer reported an unknown screen generation")
			}
			if p.generation < generation {
				return false, nil
			}
		default:
			return true, errors.New("unexpected message from screen viewer")
		}
		now := time.Now()
		if p.kind == requestIDR {
			if now.Sub(lastReset) < 2*time.Second {
				return true, errors.New("viewer could not recover the latest video generation; check FFplay and network")
			}
			options.print("Viewer requested a fresh IDR; restarting encoder inside the same Croc session")
			return false, restart()
		}
		s := decodeSample(p.payload)
		if uint64(s.lastVideoSeq) >= t.nextSequence() || s.lastVideoSeq < window.lastAck {
			return true, errors.New("invalid viewer video acknowledgement")
		}
		window.ack(s.lastVideoSeq)
		lastFeedback = now
		count, age := queue.stats()
		if now.Sub(lastReport) >= time.Second {
			kbps := float64(intervalBytes) * 8 / now.Sub(reportStart).Seconds() / 1000
			options.print("P%d gen=%d encoded/sent=%.0f kbps delivered=%d kbps player input=%.1f FPS tx=%d/%dms rx=%d/%dms unacked=%dms relative lag=%dms",
				control.current.index, generation, kbps, s.kbps, float64(s.playerFPS100)/100,
				count, age.Milliseconds(), s.queued, s.ageMS, window.age(now).Milliseconds(), s.deliveryLagMS)
			lastReport, reportStart, intervalBytes = now, now, 0
		}
		if !fixed && control.observe(s, age, window.age(now), now) {
			return false, restart()
		}
		if window.age(now) > 4*time.Second || s.deliveryLagMS > 4000 {
			lateReports++
			if lateReports >= 3 {
				return true, errors.New("persistent screen delivery backlog; use a faster connection or restart in adaptive mode")
			}
		} else {
			lateReports = 0
		}
		return false, nil
	}
	backlog := func() error {
		now := time.Now()
		if fixed || now.Sub(lastReset) < 2*time.Second || !control.lower(now) {
			return errBacklog
		}
		options.print("Sender backlog; dropping the unsent generation and lowering quality")
		return restart()
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		// Handle already queued control before selecting another video record.
		select {
		case p := <-in.records:
			end, err := handle(p)
			if end || err != nil {
				return err
			}
			continue
		default:
		}
		select {
		case <-ctx.Done():
			options.print("Screen session stopped")
			return ctx.Err()
		case err := <-in.err:
			return err
		case <-tick.C:
			if time.Since(lastFeedback) > 10*time.Second {
				return errors.New("no screen viewer feedback; check the relay or viewer")
			}
		case p := <-in.records:
			end, err := handle(p)
			if end || err != nil {
				return err
			}
		case <-encoder.done:
			if !errors.Is(encoder.err, errBacklog) {
				return encoder.err
			}
			if err := backlog(); err != nil {
				return err
			}
		default:
			f, ok := queue.pop()
			if !ok {
				select {
				case <-queue.ready:
				case <-encoder.done:
				case <-in.done:
					// Prefer a STOP already queued by the reader.
				case <-ctx.Done():
				case <-time.After(50 * time.Millisecond):
				}
				continue
			}
			if time.Since(f.at) > queue.maxAge {
				if err := backlog(); err != nil {
					return err
				}
				continue
			}
			if awaitingIDR {
				ok, idr := inspectAccessUnit(f.data)
				if !ok || !idr {
					return errors.New("FFmpeg did not start the generation with AUD, SPS, PPS and IDR")
				}
				awaitingIDR = false
			}
			window.sent(t.nextSequence(), f.at)
			if err := t.send(packet{kind: videoData, generation: generation,
				timestamp: uint64(f.at.Sub(started).Microseconds()), payload: f.data}); err != nil {
				return err
			}
			intervalBytes += uint64(len(f.data))
		}
	}
}

type startPlayback func(context.Context, quality, *frameQueue, func(frame)) (*mediaProcess, error)

func runReceiver(parent context.Context, t streamLink, options Options, openPlayer startPlayback) (err error) {
	ctx, cancel := context.WithCancel(parent)
	in := readRecords(ctx, t)
	defer func() { endSession(ctx, t, in, cancel, err) }()
	options.print("Authenticated via Croc. Buffering live H.264")
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var generation, announced uint32
	var q quality
	var queue *frameQueue
	var player *mediaProcess
	var playerDone <-chan struct{}
	var submitted atomic.Uint64
	var framesSubmitted uint64
	var receivedBytes uint64
	var lastVideoSeq uint32
	var previousReport = time.Now()
	var firstAt time.Time
	var firstTimestamp, lastTimestamp uint64
	var minTransit, lag time.Duration
	var waiting, recovering, playing bool
	var recoveryStarted time.Time

	stopPlayer := func() {
		if player != nil {
			player.stop()
			player, playerDone = nil, nil
		}
	}
	defer stopPlayer()
	reset := func() error {
		if recovering {
			return nil
		}
		recovering, recoveryStarted = true, time.Now()
		stopPlayer()
		options.print("Buffering: requesting a fresh H.264 generation")
		return t.send(packet{kind: requestIDR, generation: generation})
	}
	for {
		select {
		case <-ctx.Done():
			options.print("Screen session stopped")
			return ctx.Err()
		case err := <-in.err:
			return err
		case <-playerDone:
			if player.err == nil {
				options.print("Playback window closed")
				return t.send(packet{kind: streamStop})
			}
			options.print("%v", player.err)
			if err := reset(); err != nil {
				return err
			}
		case now := <-tick.C:
			if recovering && now.Sub(recoveryStarted) > 8*time.Second {
				return errors.New("screen playback recovery timed out")
			}
			if generation == 0 {
				continue
			}
			n := submitted.Load()
			elapsed := now.Sub(previousReport).Seconds()
			count, age := queue.stats()
			s := sample{kbps: uint32(float64(receivedBytes) * 8 / elapsed / 1000),
				playerFPS100: uint32(float64(n-framesSubmitted) * 100 / elapsed),
				queued:       uint32(count), ageMS: uint32(max(0, age.Milliseconds())),
				deliveryLagMS: uint32(min(60000, lag.Milliseconds())), lastVideoSeq: lastVideoSeq}
			if err := t.send(packet{kind: feedback, generation: generation, payload: s.marshal()}); err != nil {
				return err
			}
			if !playing && n > framesSubmitted {
				playing = true
				options.print("Playing: video submitted to FFplay for generation %d", generation)
			}
			options.print("P%d gen=%d goodput=%d kbps player input=%.1f FPS buffer=%d/%dms relative lag=%dms",
				q.index, generation, s.kbps, float64(s.playerFPS100)/100, s.queued, s.ageMS, s.deliveryLagMS)
			previousReport, framesSubmitted, receivedBytes = now, n, 0
		case p := <-in.records:
			switch p.kind {
			case streamStop:
				options.print("Sender stopped")
				return nil
			case streamError:
				return errors.New("sender reported a screen error; check sender terminal")
			case configSwitch:
				if generation == 0 || p.generation != generation+1 || announced != 0 {
					return errors.New("unexpected screen generation switch")
				}
				announced = p.generation
				stopPlayer()
			case videoConfig:
				if (generation == 0 && p.generation != 1) || (generation != 0 && p.generation != announced) {
					return errors.New("unexpected screen codec configuration")
				}
				q, err = decodeQuality(p.payload)
				if err != nil {
					return err
				}
				generation, announced = p.generation, 0
				waiting, recovering, playing = true, false, false
				firstAt, minTransit, lag = time.Time{}, 0, 0
				queue = newQueue(24, 1200*time.Millisecond)
				options.print("Buffering generation %d / P%d (%dx%d, %d FPS, target %d kbps)",
					generation, q.index, profiles[q.index].width, profiles[q.index].height, profiles[q.index].fps, q.kbps)
			case videoData:
				if generation == 0 || p.generation != generation || announced != 0 ||
					p.timestamp > uint64((24*time.Hour).Microseconds()) || p.timestamp < lastTimestamp {
					return errors.New("unexpected screen video generation or timestamp")
				}
				lastTimestamp = p.timestamp
				lastVideoSeq = uint32(p.seq)
				receivedBytes += uint64(len(p.payload))
				if recovering {
					continue
				}
				now := time.Now()
				if firstAt.IsZero() {
					firstAt, firstTimestamp = now, p.timestamp
				}
				transit := now.Sub(firstAt) - time.Duration(p.timestamp-firstTimestamp)*time.Microsecond
				minTransit = min(minTransit, transit)
				lag = transit - minTransit
				if waiting {
					if valid, idr := inspectAccessUnit(p.payload); !valid || !idr {
						if err := reset(); err != nil {
							return err
						}
						continue
					}
					player, err = openPlayer(ctx, q, queue, func(frame) { submitted.Add(1) })
					if err != nil {
						return err
					}
					playerDone, waiting = player.done, false
				}
				if err := queue.push(frame{data: p.payload, at: now}); err != nil {
					if err := reset(); err != nil {
						return err
					}
				}
			default:
				return errors.New("unexpected message from screen sender")
			}
		}
	}
}
