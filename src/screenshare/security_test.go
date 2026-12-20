package screenshare

import (
	"bytes"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/schollz/croc/v11/src/comm"
	"github.com/schollz/croc/v11/src/crypt"
	"github.com/schollz/croc/v11/src/message"
	"github.com/schollz/croc/v11/src/pakekey"
)

func TestRejectWrongMode(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() {
		_, err := authenticate(comm.New(a), "test-room", "test-passphrase", true)
		done <- err
	}()
	err := message.Send(comm.New(b), nil, message.Message{
		Type: message.TypePAKE, Version: pakekey.ProtocolVersion,
		Bytes: []byte{1}, Features: []string{message.FeatureSSHRendezvous},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("unexpected mode result: %v", err)
	}
}

func TestScreenRecordValidation(t *testing.T) {
	for _, tc := range []struct {
		name, want                             string
		alter                                  func([]byte)
		corrupt, repeat, oversized, disconnect bool
	}{
		{name: "version", want: "version", alter: func(p []byte) { p[4]++ }},
		{name: "session", want: "session", alter: func(p []byte) { p[8]++ }},
		{name: "channel", want: "channel", alter: func(p []byte) { p[6]++ }},
		{name: "length", want: "payload length", alter: func(p []byte) { p[47]++ }},
		{name: "generation", want: "generation", alter: func(p []byte) { p[27] = 0 }},
		{name: "oversized frame", want: "too large", oversized: true},
		{name: "ciphertext authentication", want: "authentication failed", corrupt: true},
		{name: "duplicate record", want: "out of sequence", repeat: true},
		{name: "disconnect", want: "EOF", disconnect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			ta, err := newTransport(comm.New(a), bytes.Repeat([]byte{27}, 32), true)
			if err != nil {
				t.Fatal(err)
			}
			tb, err := newTransport(comm.New(b), bytes.Repeat([]byte{27}, 32), false)
			if err != nil {
				t.Fatal(err)
			}
			plain := make([]byte, headerSize+1)
			copy(plain, "CSCR")
			plain[4], plain[5], plain[6] = 1, byte(videoData), 1
			copy(plain[8:], ta.id[:])
			binary.BigEndian.PutUint32(plain[24:], 1)
			binary.BigEndian.PutUint64(plain[28:], 1)
			binary.BigEndian.PutUint32(plain[44:], 1)
			plain[48] = 0x55
			if tc.alter != nil {
				tc.alter(plain)
			}
			record, err := crypt.EncryptAEAD(plain, ta.out)
			if err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				record[len(record)-1] ^= 1
			}
			written := make(chan error, 1)
			go func() {
				defer ta.close()
				a.SetWriteDeadline(time.Now().Add(time.Second))
				if tc.disconnect {
					written <- nil
					return
				}
				if tc.oversized {
					var header [8]byte
					copy(header[:], comm.MAGIC_BYTES)
					binary.LittleEndian.PutUint32(header[4:], 1<<30)
					_, err := a.Write(header[:])
					written <- err
					return
				}
				err := ta.conn.Send(record)
				if err == nil && tc.repeat {
					err = ta.conn.Send(record)
				}
				written <- err
			}()
			_, err = tb.read(time.Second)
			if tc.repeat {
				if err != nil {
					t.Fatalf("valid first record failed: %v", err)
				}
				_, err = tb.read(time.Second)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
			if err := <-written; err != nil {
				t.Fatal(err)
			}
		})
	}
}
