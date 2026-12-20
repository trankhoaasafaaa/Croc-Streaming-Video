package screenshare

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/schollz/croc/v11/src/codephrase"
)

func TestAccessUnitPacketizer(t *testing.T) {
	au1 := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 1, 0x67, 1, 0, 0, 1, 0x68, 1,
		0, 0, 1, 0x65, 1, 0, 0, 1, 0x65, 2} // two slices in one IDR picture
	au2 := []byte{0, 0, 1, 9, 0xf0, 0, 0, 1, 0x41, 1}
	input := bytes.Join([][]byte{au1, au2, au2}, nil)
	var emitted [][]byte
	err := readAccessUnits(bufio.NewReaderSize(bytes.NewReader(input), 5), func(p []byte) error {
		emitted = append(emitted, p)
		return nil
	})
	if !errors.Is(err, io.EOF) || len(emitted) != 2 || !bytes.Equal(emitted[0], au1) || !bytes.Equal(emitted[1], au2) {
		t.Fatalf("unexpected AUs: %x (%v)", emitted, err)
	}
	if ok, idr := inspectAccessUnit(emitted[0]); !ok || !idr {
		t.Fatal("expected decodable multi-slice IDR")
	}
	if ok, idr := inspectAccessUnit(emitted[1]); !ok || idr {
		t.Fatal("expected predicted frame")
	}
	if ok, idr := inspectAccessUnit(au1[12:]); ok || idr {
		t.Fatal("accepted incomplete codec configuration")
	}
}

func TestControllerLowersAndRecovers(t *testing.T) {
	now := time.Now()
	c := controller{current: quality{2, 1200}, changed: now}
	congested := sample{kbps: 950, playerFPS100: 1000, deliveryLagMS: 1100}
	if c.observe(congested, 0, 0, now.Add(5*time.Second)) ||
		!c.observe(congested, 0, 0, now.Add(6*time.Second)) || c.current != (quality{1, 500}) {
		t.Fatalf("congestion did not lower 720p to 480p: %+v", c.current)
	}
	for i := 7; i < 14; i++ {
		if c.observe(sample{kbps: 450, playerFPS100: 950}, 0, 100*time.Millisecond, now.Add(time.Duration(i)*time.Second)) {
			t.Fatal("changed during hysteresis window")
		}
	}
	if !c.observe(sample{kbps: 450, playerFPS100: 950}, 0, 100*time.Millisecond, now.Add(16*time.Second)) || c.current.index != 2 {
		t.Fatalf("stable application-limited link failed to probe up: %+v", c.current)
	}
	c.current = quality{4, 2100}
	c.estimate = 2500
	if !c.lower(now.Add(20*time.Second)) || c.current.index != 3 {
		t.Fatalf("1080p → 720p downshift failed: %+v", c.current)
	}
}

func TestFrameQueueBounds(t *testing.T) {
	q := newQueue(2, time.Second)
	for i := 0; i < 2; i++ {
		if err := q.push(frame{at: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(q.push(frame{at: time.Now()}), errBacklog) {
		t.Fatal("unbounded queue")
	}
	q.pop()
	q.pop()
	if err := q.push(frame{at: time.Now().Add(-2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(q.push(frame{at: time.Now()}), errBacklog) {
		t.Fatal("old generation continued accumulating frames")
	}
}

type testLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (l *testLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Write(p)
}

func (l *testLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.String()
}

// The pacing proxy is deliberately test-only. It limits delivery to the
// receiver, keeping the application's Croc relay, PAKE and media paths intact.
func pacedRelay(t *testing.T, addr string, rate *atomic.Int64) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		peer, err := listener.Accept()
		if err != nil {
			return
		}
		defer peer.Close()
		relay, err := net.Dial("tcp", addr)
		if err != nil {
			return
		}
		defer relay.Close()
		// Keep shaper-side kernel buffering small so tests see the new rate.
		_ = relay.(*net.TCPConn).SetReadBuffer(16 * 1024)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(relay, peer)
			_ = relay.Close()
		}()
		var b [2048]byte
		for {
			n, err := relay.Read(b[:])
			if n > 0 {
				bits := int64(n * 8)
				time.Sleep(time.Duration(bits * int64(time.Second) / rate.Load()))
				if _, err = peer.Write(b[:n]); err != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		peer.Close()
		<-done
	}()
	return listener.Addr().String()
}

// Uses actual libx264, Croc TCP relay, encrypted records and FFplay. The input
// is FFmpeg's Linux test source, so this test never opens a Windows desktop.
func TestFFmpegOverCroc(t *testing.T) {
	mode := os.Getenv("CROC_SCREEN_MEDIA_TEST")
	if mode == "" {
		t.Skip("set CROC_SCREEN_MEDIA_TEST=fixed, shaped, fixed-shaped, or soak on Linux with FFmpeg/FFplay")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	wrapper, rendered := testPlayer(t)
	ctx, relay := startRelay(t)
	timeout := 95 * time.Second
	if mode == "soak" {
		timeout = 11 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rate atomic.Int64
	rate.Store(5_000_000)
	viewerRelay := pacedRelay(t, relay, &rate)
	code, err := codephrase.GenerateSSH()
	if err != nil {
		t.Fatal(err)
	}
	senderCtx, stopSender := context.WithCancel(ctx)
	defer stopSender()
	sendLog, receiveLog := &testLog{}, &testLog{}
	sendDone, receiveDone := make(chan error, 1), make(chan error, 1)
	start := time.Now()
	go func() {
		conn, err := connect(senderCtx, relay, "test-relay", code, true, func() {})
		if err == nil {
			err = runSender(senderCtx, conn, Options{Status: sendLog}, ffmpeg, func(q quality) ([]string, error) {
				graph := fmt.Sprintf("testsrc2=size=1280x720:rate=%d,noise=alls=20:allf=t+u", profiles[q.index].fps)
				return []string{"-re", "-f", "lavfi", "-i", graph}, nil
			}, mode != "shaped")
		}
		sendDone <- err
	}()
	go func() {
		receiveDone <- watch(ctx, Options{Address: viewerRelay, Password: "test-relay", Status: receiveLog}, code, wrapper)
	}()
	var senderExited, receiverExited bool
	t.Cleanup(func() {
		cancel()
		for _, worker := range []struct {
			done   chan error
			exited bool
		}{{sendDone, senderExited}, {receiveDone, receiverExited}} {
			if worker.exited {
				continue
			}
			select {
			case <-worker.done:
			case <-time.After(8 * time.Second):
				t.Error("screen session goroutine did not stop")
			}
		}
	})
	t.Cleanup(func() {
		t.Logf("sender:\n%s\nreceiver:\n%s", sendLog.String(), receiveLog.String())
		if t.Failed() {
			data, _ := os.ReadFile(rendered)
			t.Logf("FFplay output: %.4000s", data)
		}
	})
	wait := func(timeout time.Duration, condition func() bool) bool {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if condition() {
				return true
			}
			select {
			case err := <-sendDone:
				senderExited = true
				t.Fatalf("sender stopped unexpectedly: %v", err)
			case err := <-receiveDone:
				receiverExited = true
				t.Fatalf("receiver stopped unexpectedly: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
		}
		return false
	}
	decoded := func(size string, count int) bool {
		data, _ := os.ReadFile(rendered)
		return strings.Count(string(data), "s:"+size+" ") >= count
	}
	if !wait(10*time.Second, func() bool { return decoded("1280x720", 5) }) {
		t.Fatal("FFplay failed to decode frames while live sender was still running")
	}
	t.Logf("first five decoder output frames after %s", time.Since(start).Round(time.Millisecond))
	if mode == "fixed" {
		stopSender()
		select {
		case err := <-sendDone:
			senderExited = true
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("sender did not honor cancellation: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("sender did not reap FFmpeg")
		}
		select {
		case err := <-receiveDone:
			receiverExited = true
			if err != nil || !strings.Contains(receiveLog.String(), "Sender stopped") {
				t.Fatalf("receiver did not stop after authenticated STOP: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("receiver did not reap FFplay")
		}
		return
	}
	if mode == "soak" {
		// A fixed 15 FPS profile should decode at least 8800 frames inside
		// this window. Require both 10 minutes wall time and decoded output.
		if !wait(10*time.Minute+8*time.Second, func() bool {
			return time.Since(start) >= 10*time.Minute && decoded("1280x720", 8800)
		}) {
			t.Fatal("media soak did not sustain decoded video for ten minutes")
		}
		t.Logf("media soak sustained decoded frames for %s", time.Since(start).Round(time.Second))
		return
	}
	rate.Store(1_000_000)
	t.Log("5 → 1 Mb/s")
	if mode == "shaped" {
		if !wait(40*time.Second, func() bool { return decoded("854x480", 5) }) {
			t.Fatal("no decodable 480p generation during shaped delivery")
		}
		rate.Store(5_000_000)
		t.Log("1 → 5 Mb/s")
		if !wait(30*time.Second, func() bool {
			log, _ := os.ReadFile(rendered)
			data := string(log)
			current := strings.LastIndex(data, "CROC_PLAYER_START")
			return current >= 0 && strings.Count(data, "CROC_PLAYER_START") >= 3 &&
				strings.Contains(receiveLog.String(), "Buffering generation 3") &&
				strings.Contains(receiveLog.String(), "Playing: video submitted to FFplay for generation 3") &&
				strings.Count(data[current:], "s:1280x720 ") >= 5
		}) {
			t.Fatal("did not recover to 720p on same session")
		}
		return
	}
	// Fixed mode should preserve its profile while the link is constrained.
	wait(15*time.Second, func() bool { return false })
	t.Log("fixed profile held during 15 seconds at 1 Mb/s")
	if strings.Contains(sendLog.String(), "Generation 2") {
		t.Fatal("fixed pipeline changed profile")
	}
}
