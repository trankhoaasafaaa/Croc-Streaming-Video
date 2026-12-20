package screenshare

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"crypto/hkdf"
	"github.com/schollz/croc/v11/src/codephrase"
	"github.com/schollz/croc/v11/src/comm"
	"github.com/schollz/croc/v11/src/crypt"
	"github.com/schollz/croc/v11/src/message"
	"github.com/schollz/croc/v11/src/pakekey"
	"github.com/schollz/croc/v11/src/tcp"
)

const (
	feature        = "screen-stream-v1"
	curve          = "ed25519"
	handshakeLimit = 8192
	maxVideo       = 512 * 1024
	headerSize     = 48
	waitForPeer    = 3 * time.Minute
)

type kind uint8

const (
	streamHello kind = iota + 1
	streamStart
	videoConfig
	videoData
	feedback
	configSwitch
	requestIDR
	streamStop
	streamError
)

type packet struct {
	kind       kind
	generation uint32
	seq        uint64
	timestamp  uint64 // microseconds on the sender's session clock
	payload    []byte
}

// streamLink is the session-facing interface. A later two-connection
// implementation must preserve control/video ordering at generation barriers.
type streamLink interface {
	send(packet) error
	read(time.Duration) (packet, error)
	nextSequence() uint64
	close()
}

type transport struct {
	conn             *comm.Comm
	id               [16]byte
	in, out          cipher.AEAD
	recvSeq, sendSeq uint64
	writeMu          sync.Mutex
	closeOnce        sync.Once
}

func connect(ctx context.Context, address, password, code string, sender bool, joined func()) (*transport, error) {
	parts, err := codephrase.ParseScreen(code)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	conn, _, _, _, err := tcp.ConnectToTCPServerControlContext(dialCtx, address, password, parts.RoomName)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("connect Croc relay %s: %w", address, err)
	}
	stop := context.AfterFunc(ctx, conn.Close)
	defer stop()
	joined()
	key, err := authenticate(conn, parts.RoomName, parts.PAKEPassphrase, sender)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("screen peer authentication failed (check the code and stream mode): %w", err)
	}
	t, err := newTransport(conn, key, sender)
	clear(key)
	if err == nil {
		err = t.negotiate(sender)
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("screen protocol negotiation: %w", err)
	}
	return t, nil
}

func authenticate(conn *comm.Comm, room, password string, sender bool) ([]byte, error) {
	deadline := time.Now().Add(waitForPeer)
	exchange := func(m message.Message) error {
		if err := conn.Connection().SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
		return message.Send(conn, nil, m)
	}
	receive := func(expected message.Type, pairing bool) (message.Message, error) {
		for {
			data, err := conn.ReceiveDuplex(deadline, handshakeLimit)
			if err != nil {
				return message.Message{}, err
			}
			if pairing && bytes.Equal(data, []byte{1}) {
				continue // Croc relay waiting-room keepalive
			}
			m, err := message.DecodeWithLimit(nil, data, handshakeLimit)
			if err != nil {
				return message.Message{}, err
			}
			if m.Type != expected || m.Version != pakekey.ProtocolVersion ||
				len(m.Features) != 1 || m.Features[0] != feature {
				return message.Message{}, errors.New("incompatible screen PAKE message")
			}
			return m, nil
		}
	}
	role := 0
	if sender {
		role = 1
	}
	peer, err := pakekey.Init([]byte(password), role, curve, pakekey.PurposeScreen, room)
	if err != nil {
		return nil, err
	}
	send := func(typ message.Type, payload, extra []byte) error {
		return exchange(message.Message{Type: typ, Version: pakekey.ProtocolVersion,
			Bytes: payload, Bytes2: extra, Features: []string{feature}})
	}
	var initiator, responder, salt []byte
	if !sender {
		initiator = peer.Bytes()
		if err := send(message.TypePAKE, initiator, nil); err != nil {
			return nil, err
		}
	}
	m, err := receive(message.TypePAKE, true)
	if err != nil {
		return nil, err
	}
	deadline = time.Now().Add(10 * time.Second)
	saltLength := pakekey.SaltSize
	if sender {
		saltLength = 0
	}
	if len(m.Bytes) == 0 || len(m.Bytes) > 4096 || len(m.Bytes2) != saltLength {
		return nil, errors.New("invalid screen PAKE payload")
	}
	if err := peer.Update(m.Bytes); err != nil {
		return nil, err
	}
	if sender {
		initiator, responder = m.Bytes, peer.Bytes()
		salt = make([]byte, pakekey.SaltSize)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		if err := send(message.TypePAKE, responder, salt); err != nil {
			return nil, err
		}
	} else {
		responder, salt = m.Bytes, m.Bytes2
	}
	shared, err := peer.SessionKey()
	if err != nil {
		return nil, err
	}
	keys, err := pakekey.Derive(shared, pakekey.Context{Purpose: pakekey.PurposeScreen,
		Room: room, Curve: curve, Initiator: initiator, Responder: responder, Salt: salt})
	if err != nil {
		return nil, err
	}
	if !sender {
		if err := send(message.TypePAKEConfirm, keys.ConfirmationA, nil); err != nil {
			return nil, err
		}
	}
	m, err = receive(message.TypePAKEConfirm, false)
	if err != nil {
		return nil, err
	}
	expected := keys.ConfirmationB
	if sender {
		expected = keys.ConfirmationA
	}
	if len(m.Bytes2) != 0 || !pakekey.Confirm(expected, m.Bytes) {
		return nil, errors.New("peer key confirmation rejected")
	}
	if sender {
		if err := send(message.TypePAKEConfirm, keys.ConfirmationB, nil); err != nil {
			return nil, err
		}
	}
	return keys.EncryptionKey, nil
}

func newTransport(conn *comm.Comm, key []byte, sender bool) (*transport, error) {
	material, err := hkdf.Key(sha256.New, key, nil, "croc/screen/v1/session+sender-video+receiver-control", 80)
	if err != nil {
		return nil, err
	}
	defer clear(material)
	t := &transport{conn: conn, id: [16]byte(material[:16])}
	t.out, err = crypt.NewAESGCM(material[16:48])
	if err != nil {
		return nil, err
	}
	t.in, err = crypt.NewAESGCM(material[48:80])
	if err != nil {
		return nil, err
	}
	if !sender {
		t.in, t.out = t.out, t.in
	}
	return t, nil
}

func (t *transport) negotiate(sender bool) error {
	if !sender {
		if err := t.send(packet{kind: streamHello}); err != nil {
			return err
		}
	}
	got, err := t.read(10 * time.Second)
	if err != nil {
		return err
	}
	if sender && got.kind == streamHello {
		return t.send(packet{kind: streamStart})
	}
	if !sender && got.kind == streamStart {
		return nil
	}
	return errors.New("expected screen HELLO/START")
}

func (t *transport) nextSequence() uint64 {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return t.sendSeq + 1
}

func (t *transport) close() { t.closeOnce.Do(t.conn.Close) }

func (p packet) validate() error {
	n := len(p.payload)
	valid := false
	switch p.kind {
	case streamHello, streamStart, streamStop:
		valid = n == 0 && p.generation == 0
	case streamError:
		valid = n > 0 && n <= 256 && p.generation == 0
	case configSwitch, requestIDR:
		valid = n == 0 && p.generation > 0
	case videoConfig:
		valid = n == configSize && p.generation > 0
	case feedback:
		valid = n == feedbackSize && p.generation > 0
	case videoData:
		valid = n > 0 && n <= maxVideo && p.generation > 0
	}
	if !valid || (p.kind != videoData && p.timestamp != 0) {
		return errors.New("invalid screen record type, length or generation")
	}
	return nil
}

func channel(k kind) byte {
	if k == videoData {
		return 1
	}
	return 0
}

func (t *transport) send(p packet) error {
	if err := p.validate(); err != nil {
		return err
	}
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.sendSeq >= (1<<32)-1 {
		return errors.New("screen session record limit reached")
	}
	t.sendSeq++
	plain := make([]byte, headerSize+len(p.payload))
	copy(plain[:4], "CSCR")
	plain[4], plain[5], plain[6] = 1, byte(p.kind), channel(p.kind)
	copy(plain[8:24], t.id[:])
	binary.BigEndian.PutUint32(plain[24:28], p.generation)
	binary.BigEndian.PutUint64(plain[28:36], t.sendSeq)
	binary.BigEndian.PutUint64(plain[36:44], p.timestamp)
	binary.BigEndian.PutUint32(plain[44:48], uint32(len(p.payload)))
	copy(plain[48:], p.payload)
	sealed, err := crypt.EncryptAEAD(plain, t.out)
	if err != nil {
		t.close()
		return err
	}
	if err := t.conn.Connection().SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.close()
		return err
	}
	if err := t.conn.Send(sealed); err != nil {
		t.close()
		return fmt.Errorf("screen transport write failed: %w", err)
	}
	return nil
}

func (t *transport) read(timeout time.Duration) (packet, error) {
	input, err := t.conn.ReceiveDuplex(time.Now().Add(timeout),
		headerSize+maxVideo+t.in.NonceSize()+t.in.Overhead())
	if err != nil {
		return packet{}, fmt.Errorf("screen transport read failed: %w", err)
	}
	plain, err := crypt.DecryptAEADInPlace(input, t.in)
	if err != nil {
		return packet{}, errors.New("screen record authentication failed")
	}
	if len(plain) < headerSize || string(plain[:4]) != "CSCR" || plain[4] != 1 ||
		plain[6] != channel(kind(plain[5])) || plain[7] != 0 || !bytes.Equal(plain[8:24], t.id[:]) {
		return packet{}, errors.New("unsupported screen record version, channel or session")
	}
	seq := binary.BigEndian.Uint64(plain[28:36])
	if seq != t.recvSeq+1 || seq >= 1<<32 {
		return packet{}, errors.New("screen record out of sequence")
	}
	if uint32(len(plain)-headerSize) != binary.BigEndian.Uint32(plain[44:48]) {
		return packet{}, errors.New("invalid screen record payload length")
	}
	p := packet{kind: kind(plain[5]), generation: binary.BigEndian.Uint32(plain[24:28]), seq: seq,
		timestamp: binary.BigEndian.Uint64(plain[36:44]), payload: plain[headerSize:]}
	if err := p.validate(); err != nil {
		return packet{}, err
	}
	t.recvSeq = seq
	return p, nil
}
