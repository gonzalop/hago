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
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// shortcut: Tuya Local v3.5 (0x00006699 AES-128-GCM) only; v3.3/v3.4 (0x000055aa)
// and UDP :7000 broadcast discovery are deferred until needed.

const (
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

// client is a single TCP session to a Tuya v3.5 device.
type client struct {
	conn       net.Conn
	deviceID   string
	sessionKey []byte
	seq        atomic.Uint32
	writeMu    sync.Mutex
}

// dialV35 dials the Tuya device and completes the 3-step v3.5 session key handshake.
func dialV35(ctx context.Context, host, deviceID, localKey string) (*client, error) {
	if len(localKey) != 16 {
		return nil, fmt.Errorf("tuya v3.5: local_key must be 16 bytes, got %d", len(localKey))
	}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", dialAddr(host))
	if err != nil {
		return nil, err
	}

	c := &client{
		conn:     conn,
		deviceID: deviceID,
	}
	if err := c.handshake([]byte(localKey)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *client) nextSeq() uint32 {
	return c.seq.Add(1)
}

func (c *client) handshake(localKey []byte) error {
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

	frame, err := encodeFrame6699(c.sessionKey, c.nextSeq(), cmd, payload)
	if err != nil {
		return err
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = c.conn.Write(frame)
	return err
}

func (c *client) QueryDPs() error {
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
	payload := make([]byte, 0, len(v35ProtocolHeader)+len(body))
	payload = append(payload, v35ProtocolHeader...)
	payload = append(payload, body...)
	return c.send(cmdControlNew, payload)
}

func (c *client) Heartbeat() error {
	return c.send(cmdHeartBeat, nil)
}

func (c *client) ReadFrame(timeout time.Duration) (*rawFrame, error) {
	if timeout > 0 {
		_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	} else {
		_ = c.conn.SetReadDeadline(time.Time{})
	}
	return readFrame6699(c.conn, c.sessionKey, true)
}

func (c *client) Close() error {
	return c.conn.Close()
}

// parseDPsPayload extracts the "dps" map from a Tuya v3.5 JSON payload.
// Handles optional 15-byte "3.5..." header and both {"dps":{...}} and
// {"data":{"dps":{...}}} shapes.
func parseDPsPayload(payload []byte) (map[string]any, bool) {
	if len(payload) == 0 {
		return nil, false
	}
	if bytes.HasPrefix(payload, []byte("3.5")) && len(payload) >= 15 {
		payload = payload[15:]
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
