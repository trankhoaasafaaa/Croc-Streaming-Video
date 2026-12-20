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
	"strconv"
	"time"
)

func findTool(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found in PATH; install the Windows FFmpeg build (FFmpeg and FFplay), then reopen PowerShell", name)
	}
	return path, nil
}

func checkEncoder(ctx context.Context, ffmpeg string) error {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, check := range []struct{ arg, name string }{{"-devices", "gdigrab"}, {"-encoders", "libx264"}} {
		cmd := exec.CommandContext(probe, ffmpeg, "-hide_banner", check.arg)
		prepareMediaProcess(cmd)
		output, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("FFmpeg %s: %w", check.arg, err)
		}
		if !bytes.Contains(output, []byte(" "+check.name+" ")) {
			return fmt.Errorf("FFmpeg is missing %s; install a Windows build with gdigrab and libx264", check.name)
		}
	}
	return nil
}

func encodeArgs(input []string, q quality) []string {
	p := profiles[q.index]
	fps := strconv.Itoa(p.fps)
	gop := strconv.Itoa(p.fps * 2)
	kbps := strconv.Itoa(q.kbps) + "k"
	args := append([]string{"-hide_banner", "-loglevel", "warning", "-nostdin"}, input...)
	return append(args,
		"-an", "-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1", p.width, p.height, p.width, p.height),
		"-r", fps, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
		"-pix_fmt", "yuv420p", "-bf", "0", "-g", gop, "-keyint_min", gop, "-sc_threshold", "0",
		"-b:v", kbps, "-maxrate", kbps, "-bufsize", strconv.Itoa(max(100, q.kbps/2))+"k",
		"-x264-params", "aud=1:repeat-headers=1", "-flush_packets", "1", "-f", "h264", "pipe:1")
}

func playerArgs(q quality) []string {
	return []string{"-hide_banner", "-loglevel", "warning", "-nostats", "-an",
		"-autoexit", "-window_title", "Croc Live Screen", "-noinfbuf", "-framedrop",
		"-flags", "low_delay", "-threads", "2", "-probesize", "32768", "-analyzeduration", "100000",
		"-f", "h264", "-framerate", strconv.Itoa(profiles[q.index].fps), "-i", "pipe:0"}
}

type frame struct {
	data []byte
	at   time.Time
}

type mediaProcess struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // published by closing done
}

func (p *mediaProcess) stop() {
	p.cancel()
	<-p.done
}

func startEncoder(ctx context.Context, path string, args []string, queue *frameQueue) (*mediaProcess, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, path, args...)
	prepareMediaProcess(cmd)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		pipe.Close()
		cancel()
		return nil, fmt.Errorf("start FFmpeg: %w", err)
	}
	p := &mediaProcess{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		defer cancel()
		reader := bufio.NewReaderSize(pipe, 32*1024)
		parseErr := readAccessUnits(reader, func(data []byte) error {
			return queue.push(frame{data: data, at: time.Now()})
		})
		// Reap FFmpeg after draining stdout, or kill before waiting if we stopped reading.
		if !errors.Is(parseErr, io.EOF) {
			cancel()
		}
		waitErr := cmd.Wait()
		switch {
		case !errors.Is(parseErr, io.EOF):
			p.err = parseErr
		case waitErr != nil:
			p.err = fmt.Errorf("FFmpeg capture/encode: %w (see FFmpeg output)", waitErr)
		default:
			p.err = errors.New("FFmpeg screen capture ended")
		}
	}()
	return p, nil
}

// FFmpeg emits an AUD before each picture. Split at the next AUD start code
// regardless of how the pipe chunks the stream. NAL emulation prevention
// prevents a start-code pattern inside a NAL body.
func readAccessUnits(r *bufio.Reader, emit func([]byte) error) error {
	var au []byte
	var zeros, prefix int
	for {
		b, err := r.ReadByte()
		if err != nil {
			// This pipeline is live. The final AU at a broken or canceled pipe
			// has no following delimiter to establish that it is complete.
			return err
		}
		if len(au) >= maxVideo+5 {
			return errors.New("encoded H.264 access unit exceeds screen record limit")
		}
		au = append(au, b)
		if prefix != 0 {
			if b&31 == 9 {
				end := len(au) - prefix - 1
				if end > 0 {
					if end > maxVideo {
						return errors.New("encoded H.264 access unit exceeds screen record limit")
					}
					if err := emit(au[:end:end]); err != nil {
						return err
					}
				}
				au = append(make([]byte, 0, 4096), au[end:]...)
			}
			prefix = 0
		}
		if b == 1 && zeros >= 2 {
			prefix = min(zeros, 3) + 1
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
}

func inspectAccessUnit(au []byte) (valid, randomAccess bool) {
	var nals, aud, zeros int
	var sps, pps, idr, picture, header bool
	for _, b := range au {
		if header {
			if b&0x80 != 0 {
				return false, false
			}
			typ := b & 31
			if nals == 0 && typ != 9 {
				return false, false
			}
			nals++
			switch typ {
			case 1:
				picture = true
			case 5:
				picture, idr = true, true
			case 7:
				sps = !picture
			case 8:
				pps = !picture
			case 9:
				aud++
			}
			header = false
		}
		if b == 1 && zeros >= 2 {
			header = true
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return nals > 1 && picture && aud == 1 && !header, sps && pps && idr
}

func startPlayer(ctx context.Context, path string, q quality, queue *frameQueue, played func(frame)) (*mediaProcess, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, path, playerArgs(q)...)
	prepareMediaProcess(cmd)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		in.Close()
		cancel()
		return nil, fmt.Errorf("start FFplay: %w", err)
	}
	p := &mediaProcess{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		defer cancel()
		exit := make(chan error, 1)
		go func() {
			exit <- cmd.Wait()
			cancel() // wakes a writer waiting for frames when the window is closed
		}()
		var writeFailure error
		for ctx.Err() == nil {
			f, ok := queue.pop()
			if !ok {
				select {
				case <-ctx.Done():
				case <-queue.ready:
				}
				continue
			}
			if time.Since(f.at) > queue.maxAge {
				writeFailure = errBacklog
				cancel()
				break
			}
			if _, err := in.Write(f.data); err != nil {
				break
			}
			played(f)
		}
		in.Close()
		waitErr := <-exit
		switch {
		case writeFailure != nil:
			p.err = writeFailure
		case waitErr != nil:
			p.err = fmt.Errorf("FFplay playback: %w (see FFplay output)", waitErr)
		}
	}()
	return p, nil
}
