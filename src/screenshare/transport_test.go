package screenshare

import (
	"bytes"
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/schollz/croc/v11/src/codephrase"
	"github.com/schollz/croc/v11/src/comm"
	"github.com/schollz/croc/v11/src/tcp"
)

func startRelay(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- tcp.RunWithListener(listener, "test-relay", tcp.WithCtx(ctx), tcp.WithLogLevel("error"))
	}()
	t.Cleanup(func() {
		cancel()
		if err := tcp.Ignore(<-done); err != nil {
			t.Error(err)
		}
	})
	return ctx, listener.Addr().String()
}

func TestContinuousCrocTransport(t *testing.T) {
	ctx, relay := startRelay(t)
	code, err := codephrase.GenerateSSH()
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		t   *transport
		err error
	}
	sender := make(chan result, 1)
	go func() {
		transport, err := connect(ctx, relay, "test-relay", code, true, func() {})
		sender <- result{transport, err}
	}()
	receiver, err := connect(ctx, relay, "test-relay", code, false, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.close()
	host := <-sender
	if host.err != nil {
		t.Fatal(host.err)
	}
	defer host.t.close()
	duration := time.Duration(0)
	if os.Getenv("CROC_SCREEN_SOAK") == "1" {
		duration = 10 * time.Minute
	}
	deadline := time.Now().Add(duration)
	payload := bytes.Repeat([]byte("synthetic screen record"), 800)
	for i := 0; i < 96 || time.Now().Before(deadline); i++ {
		if err := host.t.send(packet{kind: videoData, generation: 1, timestamp: uint64(i), payload: payload}); err != nil {
			t.Fatal(err)
		}
		p, err := receiver.read(time.Second)
		if err != nil || p.kind != videoData || p.timestamp != uint64(i) || !bytes.Equal(p.payload, payload) {
			t.Fatalf("unexpected video at %d: %v", i, err)
		}
		if i%10 == 0 {
			if err := receiver.send(packet{kind: feedback, generation: 1, payload: sample{kbps: 1500}.marshal()}); err != nil {
				t.Fatal(err)
			}
			p, err := host.t.read(time.Second)
			if err != nil || p.kind != feedback || decodeSample(p.payload).kbps != 1500 {
				t.Fatalf("unexpected feedback at %d: %v", i, err)
			}
		}
		if duration > 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func TestWrongScreenPassword(t *testing.T) {
	code, err := codephrase.GenerateSSH()
	if err != nil {
		t.Fatal(err)
	}
	parts, err := codephrase.ParseScreen(code)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	errs := make(chan error, 1)
	go func() {
		_, err := authenticate(comm.New(a), parts.RoomName, parts.PAKEPassphrase, true)
		a.Close()
		errs <- err
	}()
	if _, err := authenticate(comm.New(b), parts.RoomName, parts.PAKEPassphrase+"wrong", false); err == nil {
		t.Fatal("authenticated with wrong password")
	}
	if err := <-errs; err == nil {
		t.Fatal("sender accepted wrong password")
	}
}
