package tuyalocal

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	headerLen55AA  = 16 // 4 prefix + 4 seqno + 4 cmd + 4 length
	crcEndLen55AA  = 8  // 4 crc32 + 4 suffix
	hmacEndLen55AA = 36 // 32 hmac-sha256 + 4 suffix
	headerLen6699  = 14 // 2 unknown + 4 seqno + 4 cmd + 4 length
	ivLen6699      = 12
	gcmTagLen      = 16
	maxFrameBody   = 1 << 20 // 1 MiB sanity cap
	dialTimeout    = 5 * time.Second
	handshakeLimit = 5 * time.Second
)

type rawFrame struct {
	seqno   uint32
	cmd     uint32
	retcode uint32
	payload []byte
}

func dialAddr(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(DefaultPort))
}

func newGCM(key []byte) (cipher.AEAD, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+padLen)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(padLen)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("tuya: invalid PKCS7 block length")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("tuya: invalid PKCS7 padding")
	}
	for _, b := range data[len(data)-padLen:] {
		if int(b) != padLen {
			return nil, errors.New("tuya: corrupt PKCS7 padding")
		}
	}
	return data[:len(data)-padLen], nil
}

func aesECBEncryptNoPad(key, plaintext []byte) ([]byte, error) {
	if len(plaintext)%aes.BlockSize != 0 {
		return nil, errors.New("tuya: ECB plaintext not block-aligned")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(plaintext))
	for off := 0; off < len(plaintext); off += aes.BlockSize {
		blk.Encrypt(out[off:off+aes.BlockSize], plaintext[off:off+aes.BlockSize])
	}
	return out, nil
}

func aesECBEncrypt(key, plaintext []byte) ([]byte, error) {
	return aesECBEncryptNoPad(key, pkcs7Pad(plaintext, aes.BlockSize))
}

func aesECBDecrypt(key, ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("tuya: ECB ciphertext not block-aligned")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	for off := 0; off < len(ciphertext); off += aes.BlockSize {
		blk.Decrypt(out[off:off+aes.BlockSize], ciphertext[off:off+aes.BlockSize])
	}
	return pkcs7Unpad(out, aes.BlockSize)
}

// encodeFrame55AA encodes a Tuya 0x000055AA frame (CRC32 when hmacKey is nil,
// HMAC-SHA256 when hmacKey is non-empty).
func encodeFrame55AA(hmacKey []byte, seqno, cmd uint32, payload []byte) []byte {
	endLen := crcEndLen55AA
	if len(hmacKey) > 0 {
		endLen = hmacEndLen55AA
	}
	bodyLen := uint32(len(payload) + endLen)
	frame := make([]byte, headerLen55AA+len(payload)+endLen)
	binary.BigEndian.PutUint32(frame[0:4], framePrefix55AA)
	binary.BigEndian.PutUint32(frame[4:8], seqno)
	binary.BigEndian.PutUint32(frame[8:12], cmd)
	binary.BigEndian.PutUint32(frame[12:16], bodyLen)
	copy(frame[16:16+len(payload)], payload)

	headAndPayload := frame[:16+len(payload)]
	tail := frame[16+len(payload):]
	if len(hmacKey) > 0 {
		copy(tail[:32], hmacSHA256(hmacKey, headAndPayload))
		binary.BigEndian.PutUint32(tail[32:36], frameSuffix55AA)
	} else {
		binary.BigEndian.PutUint32(tail[0:4], crc32.ChecksumIEEE(headAndPayload))
		binary.BigEndian.PutUint32(tail[4:8], frameSuffix55AA)
	}
	return frame
}

// readFrame55AA reads and verifies one Tuya 0x000055AA frame from r.
// When hmacKey is non-empty it verifies a 32-byte HMAC-SHA256 trailer (v3.4);
// otherwise it verifies a 4-byte CRC32 trailer (v3.3 / UDP).
func readFrame55AA(r io.Reader, hmacKey []byte, hasRetcode bool) (*rawFrame, error) {
	var hdr [headerLen55AA]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if prefix := binary.BigEndian.Uint32(hdr[0:4]); prefix != framePrefix55AA {
		return nil, fmt.Errorf("tuya 55aa: bad frame prefix 0x%08x", prefix)
	}
	seqno := binary.BigEndian.Uint32(hdr[4:8])
	cmd := binary.BigEndian.Uint32(hdr[8:12])
	bodyLen := binary.BigEndian.Uint32(hdr[12:16])

	endLen := crcEndLen55AA
	if len(hmacKey) > 0 {
		endLen = hmacEndLen55AA
	}
	retcodeLen := 0
	if hasRetcode {
		retcodeLen = 4
	}
	if bodyLen < uint32(retcodeLen+endLen) || bodyLen > maxFrameBody {
		return nil, fmt.Errorf("tuya 55aa: invalid frame length %d", bodyLen)
	}

	body := make([]byte, int(bodyLen))
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	if suffix := binary.BigEndian.Uint32(body[len(body)-4:]); suffix != frameSuffix55AA {
		return nil, fmt.Errorf("tuya 55aa: bad frame suffix 0x%08x", suffix)
	}

	dataEnd := len(body) - endLen
	if len(hmacKey) > 0 {
		mac := hmac.New(sha256.New, hmacKey)
		mac.Write(hdr[:])
		mac.Write(body[:dataEnd])
		if !hmac.Equal(mac.Sum(nil), body[dataEnd:len(body)-4]) {
			return nil, errors.New("tuya 55aa: HMAC mismatch")
		}
	} else {
		h := crc32.NewIEEE()
		_, _ = h.Write(hdr[:])
		_, _ = h.Write(body[:dataEnd])
		want := binary.BigEndian.Uint32(body[dataEnd : len(body)-4])
		if h.Sum32() != want {
			return nil, fmt.Errorf("tuya 55aa: CRC mismatch (got 0x%08x, want 0x%08x)", h.Sum32(), want)
		}
	}

	rf := &rawFrame{seqno: seqno, cmd: cmd}
	if hasRetcode {
		rf.retcode = binary.BigEndian.Uint32(body[:4])
		rf.payload = body[4:dataEnd]
	} else {
		rf.payload = body[:dataEnd]
	}
	return rf, nil
}

// encodeFrame6699 encodes a Tuya v3.5 0x00006699 frame encrypted with key.
func encodeFrame6699(key []byte, seqno, cmd uint32, plaintext []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, ivLen6699)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, err
	}

	bodyLen := uint32(ivLen6699 + len(plaintext) + gcmTagLen)
	frame := make([]byte, 4+headerLen6699+int(bodyLen)+4)
	binary.BigEndian.PutUint32(frame[0:4], framePrefix6699)
	// Header (AAD): 2 zero bytes, seqno, cmd, bodyLen.
	frame[4] = 0
	frame[5] = 0
	binary.BigEndian.PutUint32(frame[6:10], seqno)
	binary.BigEndian.PutUint32(frame[10:14], cmd)
	binary.BigEndian.PutUint32(frame[14:18], bodyLen)

	aad := frame[4 : 4+headerLen6699]
	copy(frame[18:18+ivLen6699], iv)
	sealed := gcm.Seal(nil, iv, plaintext, aad)
	copy(frame[18+ivLen6699:18+int(bodyLen)], sealed)
	binary.BigEndian.PutUint32(frame[18+int(bodyLen):], frameSuffix6699)
	return frame, nil
}

// readFrame6699 reads and decrypts one Tuya v3.5 0x00006699 frame from r.
// hasRetcode should be true for device->client frames (which prefix decrypted
// plaintext with a 4-byte big-endian return code).
func readFrame6699(r io.Reader, key []byte, hasRetcode bool) (*rawFrame, error) {
	var hdr [4 + headerLen6699]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if prefix := binary.BigEndian.Uint32(hdr[0:4]); prefix != framePrefix6699 {
		return nil, fmt.Errorf("tuya v3.5: bad frame prefix 0x%08x", prefix)
	}
	seqno := binary.BigEndian.Uint32(hdr[6:10])
	cmd := binary.BigEndian.Uint32(hdr[10:14])
	bodyLen := binary.BigEndian.Uint32(hdr[14:18])
	if bodyLen < ivLen6699+gcmTagLen || bodyLen > maxFrameBody {
		return nil, fmt.Errorf("tuya v3.5: invalid frame length %d", bodyLen)
	}

	rest := make([]byte, int(bodyLen)+4)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, err
	}
	if suffix := binary.BigEndian.Uint32(rest[bodyLen:]); suffix != frameSuffix6699 {
		return nil, fmt.Errorf("tuya v3.5: bad frame suffix 0x%08x", suffix)
	}

	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	aad := hdr[4 : 4+headerLen6699]
	iv := rest[:ivLen6699]
	ciphertext := rest[ivLen6699:bodyLen]
	plaintext, err := gcm.Open(nil, iv, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("tuya v3.5: decrypt failed: %w", err)
	}

	rf := &rawFrame{seqno: seqno, cmd: cmd}
	if hasRetcode && len(plaintext) >= 4 {
		rf.retcode = binary.BigEndian.Uint32(plaintext[:4])
		rf.payload = plaintext[4:]
	} else {
		rf.payload = plaintext
	}
	return rf, nil
}

func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

// deriveSessionKeyV34 derives the 16-byte Tuya v3.4 session key:
// AES-128-ECB-NoPad(key=localKey, plaintext=localNonce^remoteNonce).
func deriveSessionKeyV34(localKey, localNonce, remoteNonce []byte) ([]byte, error) {
	if len(localNonce) != 16 || len(remoteNonce) != 16 {
		return nil, errors.New("tuya v3.4: nonces must be 16 bytes")
	}
	xored := make([]byte, 16)
	for i := range 16 {
		xored[i] = localNonce[i] ^ remoteNonce[i]
	}
	return aesECBEncryptNoPad(localKey, xored)
}

// deriveSessionKeyV35 derives the 16-byte Tuya v3.5 session key:
// AES-128-GCM(key=localKey, iv=localNonce[:12], plaintext=localNonce^remoteNonce)[:16].
func deriveSessionKeyV35(localKey, localNonce, remoteNonce []byte) ([]byte, error) {
	if len(localNonce) != 16 || len(remoteNonce) != 16 {
		return nil, errors.New("tuya v3.5: nonces must be 16 bytes")
	}
	xored := make([]byte, 16)
	for i := range 16 {
		xored[i] = localNonce[i] ^ remoteNonce[i]
	}
	gcm, err := newGCM(localKey)
	if err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, localNonce[:12], xored, nil)
	return sealed[:16], nil
}

// normalizeProtocolVersion canonicalizes a config entry's protocol_version
// string (e.g. "auto", "3.3", "3.4", "3.5", or empty -> "3.5").
func normalizeProtocolVersion(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", ProtocolVersion35:
		return ProtocolVersion35, nil
	case ProtocolVersion34:
		return ProtocolVersion34, nil
	case ProtocolVersion33:
		return ProtocolVersion33, nil
	case ProtocolVersionAuto:
		return ProtocolVersionAuto, nil
	default:
		return "", fmt.Errorf("tuya_local: unsupported protocol version %q (supported: auto, 3.3, 3.4, 3.5)", v)
	}
}

func needsProtocolHeader(cmd uint32) bool {
	switch cmd {
	case cmdDPQuery, cmdDPQueryNew, cmdUpdateDPs, cmdHeartBeat,
		cmdSessKeyNegStart, cmdSessKeyNegResp, cmdSessKeyNegFinish:
		return false
	default:
		return true
	}
}

// client is a single TCP session to a Tuya v3.3, v3.4, or v3.5 device.
type client struct {
	conn       net.Conn
	deviceID   string
	version    string
	sessionKey []byte // localKey for v3.3; negotiated session key for v3.4/v3.5
	seq        atomic.Uint32
	writeMu    sync.Mutex
}

// dial connects to a Tuya device using the requested protocol version
// ("3.3", "3.4", "3.5", or "auto").
func dial(ctx context.Context, host, deviceID, localKey, version string) (*client, error) {
	ver, err := normalizeProtocolVersion(version)
	if err != nil {
		return nil, err
	}
	switch ver {
	case ProtocolVersion35:
		return dialV35(ctx, host, deviceID, localKey)
	case ProtocolVersion34:
		return dialV34(ctx, host, deviceID, localKey)
	case ProtocolVersion33:
		return dialV33(ctx, host, deviceID, localKey)
	case ProtocolVersionAuto:
		return dialAuto(ctx, host, deviceID, localKey)
	default:
		return nil, fmt.Errorf("tuya_local: unsupported protocol version %q", ver)
	}
}

func dialTCP(ctx context.Context, host, localKey string) (net.Conn, error) {
	if len(localKey) != 16 {
		return nil, fmt.Errorf("tuya: local_key must be 16 bytes, got %d", len(localKey))
	}
	d := net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "tcp", dialAddr(host))
}

// dialV33 connects to a Tuya v3.3 device (no session key handshake).
func dialV33(ctx context.Context, host, deviceID, localKey string) (*client, error) {
	conn, err := dialTCP(ctx, host, localKey)
	if err != nil {
		return nil, err
	}
	return &client{
		conn:       conn,
		deviceID:   deviceID,
		version:    ProtocolVersion33,
		sessionKey: []byte(localKey),
	}, nil
}

// dialV34 dials the Tuya device and completes the 3-step v3.4 session key handshake.
func dialV34(ctx context.Context, host, deviceID, localKey string) (*client, error) {
	conn, err := dialTCP(ctx, host, localKey)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c := &client{
		conn:     conn,
		deviceID: deviceID,
		version:  ProtocolVersion34,
	}
	err = c.handshakeV34([]byte(localKey))
	stop()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// dialV35 dials the Tuya device and completes the 3-step v3.5 session key handshake.
func dialV35(ctx context.Context, host, deviceID, localKey string) (*client, error) {
	conn, err := dialTCP(ctx, host, localKey)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c := &client{
		conn:     conn,
		deviceID: deviceID,
		version:  ProtocolVersion35,
	}
	err = c.handshakeV35([]byte(localKey))
	stop()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// dialAuto probes Tuya protocol versions in order: 3.5 -> 3.4 -> 3.3.
func dialAuto(ctx context.Context, host, deviceID, localKey string) (*client, error) {
	var lastErr error
	for _, fn := range []func(context.Context, string, string, string) (*client, error){
		dialV35,
		dialV34,
	} {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c, err := fn(ctx, host, deviceID, localKey)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// v3.3 has no session handshake; verify by sending a DP query and requiring
	// a non-empty decrypted reply (proving both v3.3 framing and local_key).
	c, err := dialV33(ctx, host, deviceID, localKey)
	if err != nil {
		return nil, fmt.Errorf("tuya auto-detect failed (last=%v): %w", lastErr, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	err = c.QueryDPs()
	var rf *rawFrame
	if err == nil {
		rf, err = c.ReadFrame(handshakeLimit)
	}
	stop()
	if err != nil || rf == nil || len(rf.payload) == 0 {
		_ = c.Close()
		if err == nil {
			err = errors.New("empty v3.3 query response")
		}
		return nil, fmt.Errorf("tuya auto-detect failed (v3.5/v3.4=%v; v3.3=%w)", lastErr, err)
	}
	return c, nil
}

func (c *client) nextSeq() uint32 {
	return c.seq.Add(1)
}

func (c *client) handshakeV34(localKey []byte) error {
	if err := c.conn.SetDeadline(time.Now().Add(handshakeLimit)); err != nil {
		return err
	}
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()

	localNonce := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, localNonce); err != nil {
		return err
	}

	// Step 1: SESS_KEY_NEG_START (0x03) — ECB-encrypted localNonce, HMAC with localKey.
	encNonce, err := aesECBEncrypt(localKey, localNonce)
	if err != nil {
		return err
	}
	startFrame := encodeFrame55AA(localKey, c.nextSeq(), cmdSessKeyNegStart, encNonce)
	if _, err := c.conn.Write(startFrame); err != nil {
		return err
	}

	// Step 2: SESS_KEY_NEG_RESP (0x04).
	resp, err := readFrame55AA(c.conn, localKey, true)
	if err != nil {
		return fmt.Errorf("tuya v3.4 handshake resp: %w", err)
	}
	if resp.cmd != cmdSessKeyNegResp {
		return fmt.Errorf("tuya v3.4 handshake: expected cmd 0x04, got 0x%02x", resp.cmd)
	}
	if resp.retcode != 0 {
		return fmt.Errorf("tuya v3.4 handshake: retcode %d", resp.retcode)
	}
	plain, err := aesECBDecrypt(localKey, resp.payload)
	if err != nil {
		return fmt.Errorf("tuya v3.4 handshake decrypt: %w", err)
	}
	if len(plain) < 48 {
		return fmt.Errorf("tuya v3.4 handshake: short payload (%d bytes)", len(plain))
	}
	remoteNonce := plain[:16]
	remoteHMAC := plain[16:48]
	expectedHMAC := hmacSHA256(localKey, localNonce)
	if !hmac.Equal(remoteHMAC, expectedHMAC) {
		return errors.New("tuya v3.4 handshake: remote HMAC mismatch (check local_key)")
	}

	// Step 3: SESS_KEY_NEG_FINISH (0x05).
	clientHMAC := hmacSHA256(localKey, remoteNonce)
	encHMAC, err := aesECBEncrypt(localKey, clientHMAC)
	if err != nil {
		return err
	}
	finishFrame := encodeFrame55AA(localKey, c.nextSeq(), cmdSessKeyNegFinish, encHMAC)
	if _, err := c.conn.Write(finishFrame); err != nil {
		return err
	}

	sessionKey, err := deriveSessionKeyV34(localKey, localNonce, remoteNonce)
	if err != nil {
		return err
	}
	c.sessionKey = sessionKey
	return nil
}

func (c *client) handshakeV35(localKey []byte) error {
	if err := c.conn.SetDeadline(time.Now().Add(handshakeLimit)); err != nil {
		return err
	}
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()

	localNonce := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, localNonce); err != nil {
		return err
	}

	// Step 1: SESS_KEY_NEG_START (0x03).
	startFrame, err := encodeFrame6699(localKey, c.nextSeq(), cmdSessKeyNegStart, localNonce)
	if err != nil {
		return err
	}
	if _, err := c.conn.Write(startFrame); err != nil {
		return err
	}

	// Step 2: SESS_KEY_NEG_RESP (0x04).
	resp, err := readFrame6699(c.conn, localKey, true)
	if err != nil {
		return fmt.Errorf("tuya v3.5 handshake resp: %w", err)
	}
	if resp.cmd != cmdSessKeyNegResp {
		return fmt.Errorf("tuya v3.5 handshake: expected cmd 0x04, got 0x%02x", resp.cmd)
	}
	if resp.retcode != 0 {
		return fmt.Errorf("tuya v3.5 handshake: retcode %d", resp.retcode)
	}
	if len(resp.payload) < 48 {
		return fmt.Errorf("tuya v3.5 handshake: short payload (%d bytes)", len(resp.payload))
	}
	remoteNonce := resp.payload[:16]
	remoteHMAC := resp.payload[16:48]
	expectedHMAC := hmacSHA256(localKey, localNonce)
	if !hmac.Equal(remoteHMAC, expectedHMAC) {
		return errors.New("tuya v3.5 handshake: remote HMAC mismatch (check local_key)")
	}

	// Step 3: SESS_KEY_NEG_FINISH (0x05).
	clientHMAC := hmacSHA256(localKey, remoteNonce)
	finishFrame, err := encodeFrame6699(localKey, c.nextSeq(), cmdSessKeyNegFinish, clientHMAC)
	if err != nil {
		return err
	}
	if _, err := c.conn.Write(finishFrame); err != nil {
		return err
	}

	sessionKey, err := deriveSessionKeyV35(localKey, localNonce, remoteNonce)
	if err != nil {
		return err
	}
	c.sessionKey = sessionKey
	return nil
}

func (c *client) send(cmd uint32, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var (
		frame []byte
		err   error
	)
	switch c.version {
	case ProtocolVersion33:
		enc, err := aesECBEncrypt(c.sessionKey, payload)
		if err != nil {
			return err
		}
		if needsProtocolHeader(cmd) {
			withHdr := make([]byte, 0, len(v33ProtocolHeader)+len(enc))
			withHdr = append(withHdr, v33ProtocolHeader...)
			withHdr = append(withHdr, enc...)
			enc = withHdr
		}
		frame = encodeFrame55AA(nil, c.nextSeq(), cmd, enc)
	case ProtocolVersion34:
		plain := payload
		if needsProtocolHeader(cmd) {
			withHdr := make([]byte, 0, len(v34ProtocolHeader)+len(payload))
			withHdr = append(withHdr, v34ProtocolHeader...)
			withHdr = append(withHdr, payload...)
			plain = withHdr
		}
		enc, err := aesECBEncrypt(c.sessionKey, plain)
		if err != nil {
			return err
		}
		frame = encodeFrame55AA(c.sessionKey, c.nextSeq(), cmd, enc)
	default: // v3.5
		plain := payload
		if needsProtocolHeader(cmd) {
			withHdr := make([]byte, 0, len(v35ProtocolHeader)+len(payload))
			withHdr = append(withHdr, v35ProtocolHeader...)
			withHdr = append(withHdr, payload...)
			plain = withHdr
		}
		frame, err = encodeFrame6699(c.sessionKey, c.nextSeq(), cmd, plain)
		if err != nil {
			return err
		}
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = c.conn.Write(frame)
	return err
}

func (c *client) QueryDPs() error {
	if c.version == ProtocolVersion33 {
		b, err := json.Marshal(struct {
			GWID  string `json:"gwId"`
			DevID string `json:"devId"`
			UID   string `json:"uid"`
			T     string `json:"t"`
		}{
			GWID:  c.deviceID,
			DevID: c.deviceID,
			UID:   c.deviceID,
			T:     strconv.FormatInt(time.Now().Unix(), 10),
		})
		if err != nil {
			return err
		}
		return c.send(cmdDPQuery, b)
	}
	return c.send(cmdDPQueryNew, []byte("{}"))
}

func (c *client) UpdateDPs(ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	b, err := json.Marshal(struct {
		DPID []int `json:"dpId"`
	}{DPID: ids})
	if err != nil {
		return err
	}
	return c.send(cmdUpdateDPs, b)
}

func (c *client) SetDPs(dps map[string]any) error {
	if c.version == ProtocolVersion33 {
		body, err := json.Marshal(struct {
			DevID string         `json:"devId"`
			UID   string         `json:"uid"`
			T     string         `json:"t"`
			DPS   map[string]any `json:"dps"`
		}{
			DevID: c.deviceID,
			UID:   c.deviceID,
			T:     strconv.FormatInt(time.Now().Unix(), 10),
			DPS:   dps,
		})
		if err != nil {
			return err
		}
		return c.send(cmdControl, body)
	}
	body, err := json.Marshal(struct {
		Protocol int   `json:"protocol"`
		T        int64 `json:"t"`
		Data     struct {
			DPS map[string]any `json:"dps"`
		} `json:"data"`
	}{
		Protocol: 5,
		T:        time.Now().Unix(),
		Data: struct {
			DPS map[string]any `json:"dps"`
		}{DPS: dps},
	})
	if err != nil {
		return err
	}
	return c.send(cmdControlNew, body)
}

func (c *client) Heartbeat() error {
	if c.version == ProtocolVersion35 {
		return c.send(cmdHeartBeat, nil)
	}
	b, err := json.Marshal(struct {
		GWID  string `json:"gwId"`
		DevID string `json:"devId"`
	}{
		GWID:  c.deviceID,
		DevID: c.deviceID,
	})
	if err != nil {
		return err
	}
	return c.send(cmdHeartBeat, b)
}

func (c *client) ReadFrame(timeout time.Duration) (*rawFrame, error) {
	if timeout > 0 {
		_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	} else {
		_ = c.conn.SetReadDeadline(time.Time{})
	}
	switch c.version {
	case ProtocolVersion33:
		rf, err := readFrame55AA(c.conn, nil, true)
		if err != nil {
			return nil, err
		}
		if len(rf.payload) > 0 {
			p := rf.payload
			if bytes.HasPrefix(p, []byte("3.3")) && len(p) >= 15 {
				p = p[15:]
			}
			plain, err := aesECBDecrypt(c.sessionKey, p)
			if err != nil {
				return nil, fmt.Errorf("tuya v3.3: decrypt failed: %w", err)
			}
			rf.payload = plain
		}
		return rf, nil
	case ProtocolVersion34:
		rf, err := readFrame55AA(c.conn, c.sessionKey, true)
		if err != nil {
			return nil, err
		}
		if len(rf.payload) > 0 {
			plain, err := aesECBDecrypt(c.sessionKey, rf.payload)
			if err != nil {
				return nil, fmt.Errorf("tuya v3.4: decrypt failed: %w", err)
			}
			if bytes.HasPrefix(plain, []byte("3.4")) && len(plain) >= 15 {
				plain = plain[15:]
			}
			rf.payload = plain
		}
		return rf, nil
	default:
		return readFrame6699(c.conn, c.sessionKey, true)
	}
}

func (c *client) Close() error {
	return c.conn.Close()
}

// parseDPsPayload extracts the "dps" map from a Tuya v3.3/v3.4/v3.5 JSON payload.
// Handles optional 15-byte "3.x..." header and both {"dps":{...}} and
// {"data":{"dps":{...}}} shapes.
func parseDPsPayload(payload []byte) (map[string]any, bool) {
	if len(payload) == 0 {
		return nil, false
	}
	for _, pfx := range [][]byte{[]byte("3.5"), []byte("3.4"), []byte("3.3")} {
		if bytes.HasPrefix(payload, pfx) && len(payload) >= 15 {
			payload = payload[15:]
			break
		}
	}
	if idx := bytes.IndexByte(payload, '{'); idx > 0 {
		payload = payload[idx:]
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, false
	}
	if dps, ok := root["dps"].(map[string]any); ok {
		return normalizeDPMap(dps), true
	}
	if data, ok := root["data"].(map[string]any); ok {
		if dps, ok := data["dps"].(map[string]any); ok {
			return normalizeDPMap(dps), true
		}
	}
	return nil, false
}

func normalizeDPMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeJSONValue(v)
	}
	return out
}

func normalizeJSONValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case map[string]any:
		return normalizeDPMap(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = normalizeJSONValue(elem)
		}
		return out
	default:
		return v
	}
}
