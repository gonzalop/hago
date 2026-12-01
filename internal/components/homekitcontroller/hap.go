package homekitcontroller

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/curve25519"
)

// Accessory represents a HAP accessory returned by GET /accessories.
type Accessory struct {
	AID      int       `json:"aid"`
	Services []Service `json:"services"`
}

// Service represents a HAP service within an Accessory.
type Service struct {
	IID             int              `json:"iid"`
	Type            string           `json:"type"`
	Primary         bool             `json:"primary,omitempty"`
	Hidden          bool             `json:"hidden,omitempty"`
	Linked          []int            `json:"linked,omitempty"`
	Characteristics []Characteristic `json:"characteristics"`
}

// Characteristic represents a HAP characteristic within a Service.
type Characteristic struct {
	IID         int      `json:"iid"`
	Type        string   `json:"type"`
	Value       any      `json:"value,omitempty"`
	Perms       []string `json:"perms,omitempty"`
	Format      string   `json:"format,omitempty"`
	Unit        string   `json:"unit,omitempty"`
	MinValue    *float64 `json:"minValue,omitempty"`
	MaxValue    *float64 `json:"maxValue,omitempty"`
	MinStep     *float64 `json:"minStep,omitempty"`
	ValidValues []int    `json:"valid-values,omitempty"`
}

// CharID identifies a characteristic by (aid, iid).
type CharID struct {
	AID int
	IID int
}

// CharValue is an entry in GET/PUT /characteristics or EVENT/1.0 payloads.
type CharValue struct {
	AID    int   `json:"aid"`
	IID    int   `json:"iid"`
	Value  any   `json:"value,omitempty"`
	Ev     *bool `json:"ev,omitempty"`
	Status int   `json:"status,omitempty"`
}

func (c *Characteristic) hasPerm(p string) bool {
	return slices.Contains(c.Perms, p)
}

func (s *Service) findChar(charType string) *Characteristic {
	want := normalizeUUID(charType)
	for i := range s.Characteristics {
		if normalizeUUID(s.Characteristics[i].Type) == want {
			return &s.Characteristics[i]
		}
	}
	return nil
}

func (a *Accessory) findService(svcType string) *Service {
	want := normalizeUUID(svcType)
	for i := range a.Services {
		if normalizeUUID(a.Services[i].Type) == want {
			return &a.Services[i]
		}
	}
	return nil
}

func (a *Accessory) infoString(charType string) string {
	svc := a.findService(SvcAccessoryInformation)
	if svc == nil {
		return ""
	}
	ch := svc.findChar(charType)
	if ch == nil {
		return ""
	}
	if s, ok := ch.Value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// hapHTTPMessage is a parsed HTTP/1.1 response or EVENT/1.0 push message.
type hapHTTPMessage struct {
	Proto      string
	StatusCode int
	Headers    textproto.MIMEHeader
	Body       []byte
}

const maxHAPBodyBytes = 16 << 20

func readHAPHTTPMessage(br *bufio.Reader) (*hapHTTPMessage, error) {
	tp := textproto.NewReader(br)
	statusLine, err := tp.ReadLine()
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(statusLine, " ", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("hap: malformed status line %q", statusLine)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("hap: invalid status code in %q: %w", statusLine, err)
	}
	headers, err := tp.ReadMIMEHeader()
	if err != nil {
		return nil, err
	}

	var body []byte
	te := strings.ToLower(headers.Get("Transfer-Encoding"))
	if strings.Contains(te, "chunked") {
		body, err = readChunkedBody(br)
		if err != nil {
			return nil, err
		}
	} else if clStr := headers.Get("Content-Length"); clStr != "" {
		cl, err := strconv.Atoi(strings.TrimSpace(clStr))
		if err != nil || cl < 0 {
			return nil, fmt.Errorf("hap: invalid Content-Length %q", clStr)
		}
		if cl > maxHAPBodyBytes {
			return nil, fmt.Errorf("hap: Content-Length %d exceeds limit", cl)
		}
		if cl > 0 {
			body, err = io.ReadAll(io.LimitReader(br, int64(cl)))
			if err != nil {
				return nil, err
			}
			if len(body) != cl {
				return nil, io.ErrUnexpectedEOF
			}
		}
	}
	return &hapHTTPMessage{
		Proto:      parts[0],
		StatusCode: code,
		Headers:    headers,
		Body:       body,
	}, nil
}

func readChunkedBody(br *bufio.Reader) ([]byte, error) {
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if idx := strings.IndexByte(line, ';'); idx >= 0 {
			line = line[:idx]
		}
		size, err := strconv.ParseInt(strings.TrimSpace(line), 16, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("hap: invalid chunk size %q", line)
		}
		if size == 0 {
			// Consume trailing CRLF (and any optional trailers until empty line).
			for {
				tline, err := br.ReadString('\n')
				if err != nil {
					return nil, err
				}
				if strings.TrimSpace(tline) == "" {
					break
				}
			}
			return out.Bytes(), nil
		}
		if size > maxHAPBodyBytes || int64(out.Len())+size > maxHAPBodyBytes {
			return nil, fmt.Errorf("hap: chunked body exceeds limit")
		}
		if _, err := io.CopyN(&out, br, size); err != nil {
			return nil, err
		}
		// Consume chunk trailing CRLF.
		if _, err := br.ReadString('\n'); err != nil {
			return nil, err
		}
	}
}

func formatHAPRequest(method, path, host, contentType string, body []byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s %s HTTP/1.1\r\n", method, path)
	fmt.Fprintf(&buf, "Host: %s\r\n", host)
	if contentType != "" {
		fmt.Fprintf(&buf, "Content-Type: %s\r\n", contentType)
	}
	if len(body) > 0 || method == http.MethodPost || method == http.MethodPut {
		fmt.Fprintf(&buf, "Content-Length: %d\r\n", len(body))
	}
	buf.WriteString("\r\n")
	buf.Write(body)
	return buf.Bytes()
}

func sendRawTLV(conn net.Conn, br *bufio.Reader, host, path string, tlvBody []byte) (map[byte][]byte, error) {
	req := formatHAPRequest(http.MethodPost, path, host, "application/pairing+tlv8", tlvBody)
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	msg, err := readHAPHTTPMessage(br)
	if err != nil {
		return nil, err
	}
	if msg.StatusCode < 200 || msg.StatusCode >= 300 {
		return nil, fmt.Errorf("hap %s: HTTP %d", path, msg.StatusCode)
	}
	tlvs, err := decodeTLV8(msg.Body)
	if err != nil {
		return nil, err
	}
	if errBytes, ok := tlvs[tlvError]; ok && len(errBytes) > 0 {
		return nil, fmt.Errorf("hap %s: accessory error %s", path, tlvErrorString(errBytes[0]))
	}
	return tlvs, nil
}

func generateUUIDv4() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// PairSetup performs HAP IP Pair-Setup (M1–M6) with an unpaired accessory using
// its 8-digit HomeKit setup code ("XXX-XX-XXX") and returns HA-compatible PairingData.
func PairSetup(ctx context.Context, host string, port int, setupCode string) (PairingData, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return PairingData{}, err
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	br := bufio.NewReader(conn)

	// M1: Client -> Accessory (state=1, method=0)
	m1 := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x01}},
		tlvItem{Tag: tlvMethod, Val: []byte{methodPairSetup}},
	)
	m2, err := sendRawTLV(conn, br, addr, "/pair-setup", m1)
	if err != nil {
		return PairingData{}, fmt.Errorf("pair-setup M1/M2: %w", err)
	}
	salt := m2[tlvSalt]
	pubB := m2[tlvPublicKey]
	if len(salt) == 0 || len(pubB) == 0 {
		return PairingData{}, errors.New("pair-setup M2: missing salt or public key")
	}

	// M3: SRP proof
	srp, err := newSRPClient("Pair-Setup", setupCode)
	if err != nil {
		return PairingData{}, err
	}
	if err := srp.compute(salt, pubB); err != nil {
		return PairingData{}, err
	}
	m3 := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x03}},
		tlvItem{Tag: tlvPublicKey, Val: srp.A.Bytes()},
		tlvItem{Tag: tlvProof, Val: srp.M1},
	)
	m4, err := sendRawTLV(conn, br, addr, "/pair-setup", m3)
	if err != nil {
		return PairingData{}, fmt.Errorf("pair-setup M3/M4: %w", err)
	}
	if subtle.ConstantTimeCompare(m4[tlvProof], srp.M2) != 1 {
		return PairingData{}, errors.New("pair-setup M4: server SRP proof mismatch")
	}

	// M5: Exchange Ed25519 long-term identity encrypted with SRP session key.
	iosPairingID, err := generateUUIDv4()
	if err != nil {
		return PairingData{}, err
	}
	iosPub, iosPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return PairingData{}, err
	}
	iosDeviceX, err := hkdfSHA512(srp.K, []byte("Pair-Setup-Controller-Sign-Salt"), []byte("Pair-Setup-Controller-Sign-Info"))
	if err != nil {
		return PairingData{}, err
	}
	var iosDeviceInfo bytes.Buffer
	iosDeviceInfo.Write(iosDeviceX)
	iosDeviceInfo.WriteString(iosPairingID)
	iosDeviceInfo.Write(iosPub)
	iosSig := ed25519.Sign(iosPriv, iosDeviceInfo.Bytes())

	subTLV := encodeTLV8(
		tlvItem{Tag: tlvIdentifier, Val: []byte(iosPairingID)},
		tlvItem{Tag: tlvPublicKey, Val: iosPub},
		tlvItem{Tag: tlvSignature, Val: iosSig},
	)
	encKey, err := hkdfSHA512(srp.K, []byte("Pair-Setup-Encrypt-Salt"), []byte("Pair-Setup-Encrypt-Info"))
	if err != nil {
		return PairingData{}, err
	}
	encM5, err := hapSeal(encKey, hapNonceString("PS-Msg05"), subTLV, nil)
	if err != nil {
		return PairingData{}, err
	}
	m5 := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x05}},
		tlvItem{Tag: tlvEncryptedData, Val: encM5},
	)
	m6, err := sendRawTLV(conn, br, addr, "/pair-setup", m5)
	if err != nil {
		return PairingData{}, fmt.Errorf("pair-setup M5/M6: %w", err)
	}
	encM6 := m6[tlvEncryptedData]
	if len(encM6) == 0 {
		return PairingData{}, errors.New("pair-setup M6: missing encrypted data")
	}
	plainM6, err := hapOpen(encKey, hapNonceString("PS-Msg06"), encM6, nil)
	if err != nil {
		return PairingData{}, fmt.Errorf("pair-setup M6 decrypt: %w", err)
	}
	m6Sub, err := decodeTLV8(plainM6)
	if err != nil {
		return PairingData{}, fmt.Errorf("pair-setup M6 sub-tlv: %w", err)
	}
	accID := string(m6Sub[tlvIdentifier])
	accLTPK := m6Sub[tlvPublicKey]
	accSig := m6Sub[tlvSignature]
	if accID == "" || len(accLTPK) != ed25519.PublicKeySize || len(accSig) != ed25519.SignatureSize {
		return PairingData{}, errors.New("pair-setup M6: incomplete accessory identity")
	}
	accX, err := hkdfSHA512(srp.K, []byte("Pair-Setup-Accessory-Sign-Salt"), []byte("Pair-Setup-Accessory-Sign-Info"))
	if err != nil {
		return PairingData{}, err
	}
	var accInfo bytes.Buffer
	accInfo.Write(accX)
	accInfo.WriteString(accID)
	accInfo.Write(accLTPK)
	if !ed25519.Verify(ed25519.PublicKey(accLTPK), accInfo.Bytes(), accSig) {
		return PairingData{}, errors.New("pair-setup M6: invalid accessory signature")
	}

	return PairingData{
		AccessoryPairingID: accID,
		AccessoryIP:        host,
		AccessoryIPs:       []string{host},
		AccessoryPort:      port,
		AccessoryLTPK:      hex.EncodeToString(accLTPK),
		IOSPairingID:       iosPairingID,
		IOSDeviceLTSK:      hex.EncodeToString(iosPriv.Seed()),
		IOSDeviceLTPK:      hex.EncodeToString(iosPub),
	}, nil
}

// hapClient is a persistent, Pair-Verified encrypted HAP IP connection.
type hapClient struct {
	addr    string
	sess    *hapSessionConn
	onEvent func([]CharValue)

	reqMu   sync.Mutex // serializes HTTP/1.1 requests over the single HAP socket
	respCh  chan *hapHTTPMessage
	errCh   chan error
	closing chan struct{}
	closed  chan struct{}
	closeMu sync.Mutex
	isClose bool
}

// dialHAP dials a paired HAP IP accessory, completes Pair-Verify (M1–M4), and
// starts the background encrypted reader loop.
func dialHAP(ctx context.Context, p PairingData, onEvent func([]CharValue)) (*hapClient, error) {
	iosPriv, err := p.ed25519PrivateKey()
	if err != nil {
		return nil, err
	}
	accPub, err := p.accessoryPublicKey()
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(p.AccessoryIP, strconv.Itoa(p.AccessoryPort))
	var dialer net.Dialer
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	br := bufio.NewReader(rawConn)

	// Pair-Verify M1: ephemeral Curve25519 public key.
	ephPriv, ephPub, err := x25519Keypair()
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	m1 := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x01}},
		tlvItem{Tag: tlvPublicKey, Val: ephPub},
	)
	m2, err := sendRawTLV(rawConn, br, addr, "/pair-verify", m1)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("pair-verify M1/M2: %w", err)
	}
	accEphPub := m2[tlvPublicKey]
	encM2 := m2[tlvEncryptedData]
	if len(accEphPub) != 32 || len(encM2) == 0 {
		_ = rawConn.Close()
		return nil, errors.New("pair-verify M2: missing public key or encrypted data")
	}

	sharedSecret, err := curve25519.X25519(ephPriv, accEphPub)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	sessionKey, err := hkdfSHA512(sharedSecret, []byte("Pair-Verify-Encrypt-Salt"), []byte("Pair-Verify-Encrypt-Info"))
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	plainM2, err := hapOpen(sessionKey, hapNonceString("PV-Msg02"), encM2, nil)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("pair-verify M2 decrypt: %w", err)
	}
	m2Sub, err := decodeTLV8(plainM2)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("pair-verify M2 sub-tlv: %w", err)
	}
	accID := string(m2Sub[tlvIdentifier])
	accSig := m2Sub[tlvSignature]
	if normalizeHKID(accID) != normalizeHKID(p.AccessoryPairingID) {
		_ = rawConn.Close()
		return nil, fmt.Errorf("pair-verify M2: accessory ID mismatch (%q != %q)", accID, p.AccessoryPairingID)
	}
	var accInfo bytes.Buffer
	accInfo.Write(accEphPub)
	accInfo.WriteString(accID)
	accInfo.Write(ephPub)
	if !ed25519.Verify(accPub, accInfo.Bytes(), accSig) {
		_ = rawConn.Close()
		return nil, errors.New("pair-verify M2: invalid accessory signature")
	}

	// Pair-Verify M3: sign our ephemeral pubkey + iOSPairingID + accessory ephemeral pubkey.
	var iosInfo bytes.Buffer
	iosInfo.Write(ephPub)
	iosInfo.WriteString(p.IOSPairingID)
	iosInfo.Write(accEphPub)
	iosSig := ed25519.Sign(iosPriv, iosInfo.Bytes())

	m3Sub := encodeTLV8(
		tlvItem{Tag: tlvIdentifier, Val: []byte(p.IOSPairingID)},
		tlvItem{Tag: tlvSignature, Val: iosSig},
	)
	encM3, err := hapSeal(sessionKey, hapNonceString("PV-Msg03"), m3Sub, nil)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	m3 := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x03}},
		tlvItem{Tag: tlvEncryptedData, Val: encM3},
	)
	if _, err := sendRawTLV(rawConn, br, addr, "/pair-verify", m3); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("pair-verify M3/M4: %w", err)
	}

	// Clear handshake deadline; derive transport session keys.
	_ = rawConn.SetDeadline(time.Time{})
	writeKey, err := hkdfSHA512(sharedSecret, []byte("Control-Salt"), []byte("Control-Write-Encryption-Key"))
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	readKey, err := hkdfSHA512(sharedSecret, []byte("Control-Salt"), []byte("Control-Read-Encryption-Key"))
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}

	sess := newHAPSessionConn(rawConn, writeKey, readKey)
	c := &hapClient{
		addr:    addr,
		sess:    sess,
		onEvent: onEvent,
		respCh:  make(chan *hapHTTPMessage, 1),
		errCh:   make(chan error, 1),
		closing: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *hapClient) readLoop() {
	defer close(c.closed)
	br := bufio.NewReader(c.sess)
	for {
		msg, err := readHAPHTTPMessage(br)
		if err != nil {
			select {
			case c.errCh <- err:
			default:
			}
			return
		}
		if strings.HasPrefix(msg.Proto, "EVENT/") {
			var payload struct {
				Characteristics []CharValue `json:"characteristics"`
			}
			if err := json.Unmarshal(msg.Body, &payload); err == nil && len(payload.Characteristics) > 0 && c.onEvent != nil {
				c.onEvent(payload.Characteristics)
			}
			continue
		}
		select {
		case c.respCh <- msg:
		case <-c.closing:
			return
		}
	}
}

func (c *hapClient) do(ctx context.Context, method, path, contentType string, body []byte) (*hapHTTPMessage, error) {
	c.reqMu.Lock()
	defer c.reqMu.Unlock()

	req := formatHAPRequest(method, path, c.addr, contentType, body)
	if _, err := c.sess.Write(req); err != nil {
		return nil, err
	}
	select {
	case msg := <-c.respCh:
		return msg, nil
	case err := <-c.errCh:
		return nil, err
	case <-c.closed:
		return nil, io.EOF
	case <-ctx.Done():
		_ = c.Close()
		return nil, ctx.Err()
	}
}

func (c *hapClient) GetAccessories(ctx context.Context) ([]Accessory, error) {
	msg, err := c.do(ctx, http.MethodGet, "/accessories", "", nil)
	if err != nil {
		return nil, err
	}
	if msg.StatusCode < 200 || msg.StatusCode >= 300 {
		return nil, fmt.Errorf("hap GET /accessories: HTTP %d", msg.StatusCode)
	}
	var resp struct {
		Accessories []Accessory `json:"accessories"`
	}
	if err := json.Unmarshal(msg.Body, &resp); err != nil {
		return nil, fmt.Errorf("hap GET /accessories decode: %w", err)
	}
	return resp.Accessories, nil
}

const (
	maxCharacteristicsPerRequest = 49
	methodRemovePairing          = 0x04
)

func (c *hapClient) GetCharacteristics(ctx context.Context, ids []CharID) ([]CharValue, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var all []CharValue
	for start := 0; start < len(ids); start += maxCharacteristicsPerRequest {
		end := min(start+maxCharacteristicsPerRequest, len(ids))
		batch := ids[start:end]
		parts := make([]string, len(batch))
		for i, id := range batch {
			parts[i] = fmt.Sprintf("%d.%d", id.AID, id.IID)
		}
		path := "/characteristics?id=" + strings.Join(parts, ",")
		msg, err := c.do(ctx, http.MethodGet, path, "", nil)
		if err != nil {
			return nil, err
		}
		if msg.StatusCode != http.StatusOK && msg.StatusCode != http.StatusMultiStatus {
			return nil, fmt.Errorf("hap GET /characteristics: HTTP %d", msg.StatusCode)
		}
		var resp struct {
			Characteristics []CharValue `json:"characteristics"`
		}
		if err := json.Unmarshal(msg.Body, &resp); err != nil {
			return nil, fmt.Errorf("hap GET /characteristics decode: %w", err)
		}
		all = append(all, resp.Characteristics...)
	}
	return all, nil
}

// RemovePairing sends a HAP Remove Pairing (method 0x04) TLV8 request to POST /pairings.
func (c *hapClient) RemovePairing(ctx context.Context, pairingID string) error {
	body := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x01}},
		tlvItem{Tag: tlvMethod, Val: []byte{methodRemovePairing}},
		tlvItem{Tag: tlvIdentifier, Val: []byte(pairingID)},
	)
	msg, err := c.do(ctx, http.MethodPost, "/pairings", "application/pairing+tlv8", body)
	if err != nil {
		return err
	}
	if msg.StatusCode < 200 || msg.StatusCode >= 300 {
		return fmt.Errorf("hap POST /pairings: HTTP %d", msg.StatusCode)
	}
	tlvs, err := decodeTLV8(msg.Body)
	if err != nil {
		return fmt.Errorf("hap POST /pairings decode: %w", err)
	}
	if errBytes := tlvs[tlvError]; len(errBytes) > 0 && errBytes[0] != 0 {
		return fmt.Errorf("hap remove pairing error 0x%02x", errBytes[0])
	}
	return nil
}

func (c *hapClient) PutCharacteristics(ctx context.Context, updates []CharValue) error {
	if len(updates) == 0 {
		return nil
	}
	body, err := json.Marshal(struct {
		Characteristics []CharValue `json:"characteristics"`
	}{Characteristics: updates})
	if err != nil {
		return err
	}
	msg, err := c.do(ctx, http.MethodPut, "/characteristics", "application/hap+json", body)
	if err != nil {
		return err
	}
	if msg.StatusCode != http.StatusNoContent && msg.StatusCode != http.StatusOK && msg.StatusCode != http.StatusMultiStatus {
		return fmt.Errorf("hap PUT /characteristics: HTTP %d", msg.StatusCode)
	}
	if msg.StatusCode == http.StatusMultiStatus {
		var resp struct {
			Characteristics []CharValue `json:"characteristics"`
		}
		if err := json.Unmarshal(msg.Body, &resp); err == nil {
			for _, cv := range resp.Characteristics {
				if cv.Status != 0 {
					return fmt.Errorf("hap PUT /characteristics: %d.%d status %d", cv.AID, cv.IID, cv.Status)
				}
			}
		}
	}
	return nil
}

func (c *hapClient) Subscribe(ctx context.Context, ids []CharID) error {
	if len(ids) == 0 {
		return nil
	}
	ev := true
	updates := make([]CharValue, len(ids))
	for i, id := range ids {
		updates[i] = CharValue{AID: id.AID, IID: id.IID, Ev: &ev}
	}
	return c.PutCharacteristics(ctx, updates)
}

func (c *hapClient) Closed() <-chan struct{} {
	return c.closed
}

func (c *hapClient) Close() error {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.isClose {
		return nil
	}
	c.isClose = true
	close(c.closing)
	return c.sess.Close()
}

// convertValue mirrors aiohomekit's check_convert_value for numeric and bool
// formats: bools are sent as 1/0, numbers are clamped to minValue/maxValue
// and snapped to minStep (offset from minValue, rounding half up at 6
// significant digits like its Decimal context). Devices such as ecobee
// thermostats reject values that are off the step grid.
func convertValue(ch Characteristic, v any) any {
	if ch.Format == "bool" {
		if f, ok := toFloat64(v); ok {
			if f != 0 {
				return 1
			}
			return 0
		}
		return v
	}
	isInt := isIntFormat(ch.Format)
	if !isInt && ch.Format != "float" {
		return v
	}
	f, ok := toFloat64(v)
	if !ok {
		return v
	}
	if ch.MinValue != nil {
		f = math.Max(*ch.MinValue, f)
	}
	if ch.MaxValue != nil {
		f = math.Min(*ch.MaxValue, f)
	}
	if ch.MinStep != nil && *ch.MinStep > 0 {
		offset := 0.0
		if ch.MinValue != nil {
			offset = *ch.MinValue
		}
		q := round6((f - offset) / *ch.MinStep)
		f = round6(offset + round6(math.Round(q)**ch.MinStep))
	}
	if isInt {
		return int(math.Round(f))
	}
	return f
}

// round6 rounds f to 6 significant digits.
func round6(f float64) float64 {
	r, err := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 6, 64), 64)
	if err != nil {
		return f
	}
	return r
}
