package screenshare

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/schollz/croc/v11/src/codephrase"
)

// TestCodecGenerations uses actual encoded samples and an actual FFplay
// decoder over one authenticated relay session. After an invalid generation,
// the receiver must request a new IDR before it opens the next player.
func TestCodecGenerations(t *testing.T) {
	if os.Getenv("CROC_SCREEN_CODEC_TEST") != "1" {
		t.Skip("set CROC_SCREEN_CODEC_TEST=1 on Linux with FFmpeg and FFplay")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	wrapper, decoded := testPlayer(t)
	ctx, relay := startRelay(t)
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	plans := []struct {
		q        quality
		pictures [][]byte
	}{{q: quality{4, 3500}}, {q: quality{2, 1200}}, {q: quality{1, 500}}, {q: quality{2, 720}}}
	for i := range plans {
		q := plans[i].q
		args := encodeArgs([]string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=1280x720:rate=%d", profiles[q.index].fps), "-frames:v", "12"}, q)
		cmd := exec.CommandContext(ctx, ffmpeg, args...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		err = readAccessUnits(bufio.NewReader(bytes.NewReader(out)), func(data []byte) error {
			plans[i].pictures = append(plans[i].pictures, data)
			return nil
		})
		if !errors.Is(err, io.EOF) || len(plans[i].pictures) < 5 {
			t.Fatalf("failed to packetize generation %d: %v", i, err)
		}
	}
	code, err := codephrase.GenerateSSH()
	if err != nil {
		t.Fatal(err)
	}
	viewer := make(chan error, 1)
	logs := &testLog{}
	go func() {
		viewer <- watch(ctx, Options{Address: relay, Password: "test-relay", Status: logs}, code, wrapper)
	}()
	t.Cleanup(func() { t.Log(logs.String()) })
	host, err := connect(ctx, relay, "test-relay", code, true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	st := time.Now()
	in := readRecords(ctx, host)
	defer func() { cancel(); host.close(); <-in.done }()
	send := func(p packet) {
		t.Helper()
		if err := host.send(p); err != nil {
			t.Fatal(err)
		}
	}
	var gen uint32
	for i, plan := range plans {
		gen++
		if gen > 1 {
			send(packet{kind: configSwitch, generation: gen})
		}
		send(packet{kind: videoConfig, generation: gen, payload: plan.q.marshal()})
		if i == 3 {
			send(packet{kind: videoData, generation: gen, timestamp: uint64(time.Since(st).Microseconds()), payload: []byte{0, 0, 1, 9, 0xf0, 0, 0, 1, 0x41, 0x01}})
			deadline := time.After(3 * time.Second)
		waitIDR:
			for {
				select {
				case p := <-in.records:
					if p.kind == requestIDR && p.generation == gen {
						break waitIDR
					}
				case <-deadline:
					t.Fatal("viewer did not request IDR after incomplete codec configuration")
				case err := <-in.err:
					t.Fatal(err)
				}
			}
			gen++
			send(packet{kind: configSwitch, generation: gen})
			send(packet{kind: videoConfig, generation: gen, payload: plan.q.marshal()})
		}
		profile := profiles[plan.q.index]
		size := fmt.Sprintf("s:%dx%d ", profile.width, profile.height)
		before, _ := os.ReadFile(decoded)
		for _, au := range plan.pictures {
			send(packet{kind: videoData, generation: gen, timestamp: uint64(time.Since(st).Microseconds()), payload: au})
			time.Sleep(time.Second / time.Duration(profile.fps))
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			output, _ := os.ReadFile(decoded)
			if strings.Count(string(output), size)-strings.Count(string(before), size) >= 5 {
				t.Logf("generation %d: FFplay decoded %dx%d", gen, profile.width, profile.height)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no decoded %s video from generation %d", size, gen)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	send(packet{kind: streamStop})
	select {
	case err := <-viewer:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("viewer did not stop after STOP")
	}
}

func testPlayer(t *testing.T) (string, string) {
	t.Helper()
	ffplay, err := exec.LookPath("ffplay")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SDL_VIDEODRIVER", "dummy")
	t.Setenv("SDL_AUDIODRIVER", "dummy")
	dir := t.TempDir()
	wrapper, rendered := filepath.Join(dir, "play"), filepath.Join(dir, "decoded.log")
	t.Setenv("CROC_TEST_REAL_FFPLAY", ffplay)
	t.Setenv("CROC_TEST_DECODED", rendered)
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\necho CROC_PLAYER_START >>\"$CROC_TEST_DECODED\"\nexec \"$CROC_TEST_REAL_FFPLAY\" \"$@\" -loglevel info -vf showinfo >>\"$CROC_TEST_DECODED\" 2>&1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper, rendered
}
