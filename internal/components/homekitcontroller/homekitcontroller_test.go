package homekitcontroller

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"golang.org/x/crypto/curve25519"
)

// fakeHAPServer is an in-process HAP IP accessory/bridge implementing
// Pair-Setup (SRP-6a), Pair-Verify, encrypted framing, /accessories,
// /characteristics, and EVENT/1.0 push notifications.
type fakeHAPServer struct {
	ln          net.Listener
	host        string
	port        int
	setupCode   string
	accessoryID string
	accPub      ed25519.PublicKey
	accPriv     ed25519.PrivateKey

	mu              sync.Mutex
	paired          map[string]ed25519.PublicKey
	accessories     []Accessory
	values          map[CharID]any
	puts            []CharValue
	subConns        map[*hapSessionConn]bool
	closed          bool
	corruptM4Proof  bool
	corruptM6Sig    bool
	corruptM2Sig    bool
	wrongM2ID       bool
	pairingsErrByte byte
	removedPairings []string
}

func newFakeHAPServer(t *testing.T, setupCode string, accs []Accessory) *fakeHAPServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	vals := make(map[CharID]any)
	for _, a := range accs {
		for _, svc := range a.Services {
			for _, ch := range svc.Characteristics {
				if ch.Value != nil {
					vals[CharID{AID: a.AID, IID: ch.IID}] = ch.Value
				}
			}
		}
	}
	s := &fakeHAPServer{
		ln:          ln,
		host:        "127.0.0.1",
		port:        addr.Port,
		setupCode:   setupCode,
		accessoryID: "AA:BB:CC:DD:EE:FF",
		accPub:      pub,
		accPriv:     priv,
		paired:      make(map[string]ed25519.PublicKey),
		accessories: accs,
		values:      vals,
		subConns:    make(map[*hapSessionConn]bool),
	}
	go s.acceptLoop()
	t.Cleanup(func() { s.close() })
	return s
}

func (s *fakeHAPServer) close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.subConns {
		_ = c.Close()
	}
	s.mu.Unlock()
	_ = s.ln.Close()
}

func (s *fakeHAPServer) dropAllClients() {
	s.mu.Lock()
	for c := range s.subConns {
		_ = c.Close()
	}
	s.mu.Unlock()
}

func (s *fakeHAPServer) pushEvent(changes []CharValue) {
	s.mu.Lock()
	for _, ch := range changes {
		s.values[CharID{AID: ch.AID, IID: ch.IID}] = ch.Value
	}
	conns := make([]*hapSessionConn, 0, len(s.subConns))
	for c := range s.subConns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	body, _ := json.Marshal(struct {
		Characteristics []CharValue `json:"characteristics"`
	}{Characteristics: changes})
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "EVENT/1.0 200 OK\r\nContent-Type: application/hap+json\r\nContent-Length: %d\r\n\r\n", len(body))
	buf.Write(body)
	for _, c := range conns {
		_, _ = c.Write(buf.Bytes())
	}
}

func (s *fakeHAPServer) recordedPuts() []CharValue {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CharValue, len(s.puts))
	copy(out, s.puts)
	return out
}

func (s *fakeHAPServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func readServerHTTPRequest(br *bufio.Reader) (method, path string, body []byte, err error) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return "", "", nil, err
	}
	body, err = io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return "", "", nil, err
	}
	return req.Method, req.URL.RequestURI(), body, nil
}

func writeHTTPResp(w io.Writer, status int, contentType string, body []byte) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	if contentType != "" {
		fmt.Fprintf(&buf, "Content-Type: %s\r\n", contentType)
	}
	if len(body) > 0 {
		fmt.Fprintf(&buf, "Content-Length: %d\r\n", len(body))
	}
	buf.WriteString("\r\n")
	buf.Write(body)
	_, err := w.Write(buf.Bytes())
	return err
}

func (s *fakeHAPServer) handleConn(raw net.Conn) {
	defer func() { _ = raw.Close() }()
	br := bufio.NewReader(raw)

	// SRP state for Pair-Setup on this socket.
	var srpSalt []byte
	var srpVerifier, srpB, srpBPriv *big.Int
	var srpK []byte

	// Pair-Verify state for this socket.
	var pvShared, pvSessionKey, pvAccEphPub, pvCliEphPub []byte

	for {
		method, path, body, err := readServerHTTPRequest(br)
		if err != nil {
			return
		}
		switch path {
		case "/pair-setup":
			tlvs, err := decodeTLV8(body)
			if err != nil {
				return
			}
			state := tlvs[tlvState][0]
			switch state {
			case 0x01:
				srpSalt = make([]byte, 16)
				_, _ = io.ReadFull(rand.Reader, srpSalt)
				inner := sha512Sum([]byte("Pair-Setup:" + s.setupCode))
				x := new(big.Int).SetBytes(sha512Sum(srpSalt, inner))
				srpVerifier = new(big.Int).Exp(srpG, x, srpN)

				bBytes := make([]byte, 32)
				_, _ = io.ReadFull(rand.Reader, bBytes)
				srpBPriv = new(big.Int).SetBytes(bBytes)
				k := new(big.Int).SetBytes(sha512Sum(padBig(srpN, srpNLen), padBig(srpG, srpNLen)))
				kv := new(big.Int).Mul(k, srpVerifier)
				gb := new(big.Int).Exp(srpG, srpBPriv, srpN)
				srpB = new(big.Int).Mod(new(big.Int).Add(kv, gb), srpN)

				resp := encodeTLV8(
					tlvItem{Tag: tlvState, Val: []byte{0x02}},
					tlvItem{Tag: tlvPublicKey, Val: srpB.Bytes()},
					tlvItem{Tag: tlvSalt, Val: srpSalt},
				)
				if err := writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp); err != nil {
					return
				}
			case 0x03:
				A := new(big.Int).SetBytes(tlvs[tlvPublicKey])
				u := new(big.Int).SetBytes(sha512Sum(padBig(A, srpNLen), padBig(srpB, srpNLen)))
				vu := new(big.Int).Exp(srpVerifier, u, srpN)
				base := new(big.Int).Mod(new(big.Int).Mul(A, vu), srpN)
				S := new(big.Int).Exp(base, srpBPriv, srpN)
				srpK = sha512Sum(padBig(S, srpNLen))

				hN := sha512Sum(padBig(srpN, srpNLen))
				hG := sha512Sum(srpG.Bytes())
				hNXorG := make([]byte, len(hN))
				for i := range hN {
					hNXorG[i] = hN[i] ^ hG[i]
				}
				hI := sha512Sum([]byte("Pair-Setup"))
				expM1 := sha512Sum(hNXorG, hI, srpSalt, A.Bytes(), srpB.Bytes(), srpK)
				if subtle.ConstantTimeCompare(tlvs[tlvProof], expM1) != 1 {
					resp := encodeTLV8(
						tlvItem{Tag: tlvState, Val: []byte{0x04}},
						tlvItem{Tag: tlvError, Val: []byte{tlvErrAuthentication}},
					)
					_ = writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp)
					return
				}
				m2 := sha512Sum(A.Bytes(), expM1, srpK)
				if s.corruptM4Proof {
					m2[0] ^= 0xff
				}
				resp := encodeTLV8(
					tlvItem{Tag: tlvState, Val: []byte{0x04}},
					tlvItem{Tag: tlvProof, Val: m2},
				)
				if err := writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp); err != nil {
					return
				}
			case 0x05:
				encKey, _ := hkdfSHA512(srpK, []byte("Pair-Setup-Encrypt-Salt"), []byte("Pair-Setup-Encrypt-Info"))
				plain, err := hapOpen(encKey, hapNonceString("PS-Msg05"), tlvs[tlvEncryptedData], nil)
				if err != nil {
					return
				}
				sub, err := decodeTLV8(plain)
				if err != nil {
					return
				}
				iosID := string(sub[tlvIdentifier])
				iosPub := ed25519.PublicKey(sub[tlvPublicKey])
				s.mu.Lock()
				s.paired[iosID] = iosPub
				s.mu.Unlock()

				accX, _ := hkdfSHA512(srpK, []byte("Pair-Setup-Accessory-Sign-Salt"), []byte("Pair-Setup-Accessory-Sign-Info"))
				var accInfo bytes.Buffer
				accInfo.Write(accX)
				accInfo.WriteString(s.accessoryID)
				accInfo.Write(s.accPub)
				accSig := ed25519.Sign(s.accPriv, accInfo.Bytes())
				if s.corruptM6Sig {
					accSig[0] ^= 0xff
				}

				m6Sub := encodeTLV8(
					tlvItem{Tag: tlvIdentifier, Val: []byte(s.accessoryID)},
					tlvItem{Tag: tlvPublicKey, Val: s.accPub},
					tlvItem{Tag: tlvSignature, Val: accSig},
				)
				encM6, _ := hapSeal(encKey, hapNonceString("PS-Msg06"), m6Sub, nil)
				resp := encodeTLV8(
					tlvItem{Tag: tlvState, Val: []byte{0x06}},
					tlvItem{Tag: tlvEncryptedData, Val: encM6},
				)
				_ = writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp)
				return
			}

		case "/pair-verify":
			tlvs, err := decodeTLV8(body)
			if err != nil {
				return
			}
			state := tlvs[tlvState][0]
			switch state {
			case 0x01:
				pvCliEphPub = tlvs[tlvPublicKey]
				accEphPriv, accEphPub, err := x25519Keypair()
				if err != nil {
					return
				}
				pvAccEphPub = accEphPub
				pvShared, err = curve25519.X25519(accEphPriv, pvCliEphPub)
				if err != nil {
					return
				}
				pvSessionKey, _ = hkdfSHA512(pvShared, []byte("Pair-Verify-Encrypt-Salt"), []byte("Pair-Verify-Encrypt-Info"))

				var accInfo bytes.Buffer
				accInfo.Write(pvAccEphPub)
				accInfo.WriteString(s.accessoryID)
				accInfo.Write(pvCliEphPub)
				accSig := ed25519.Sign(s.accPriv, accInfo.Bytes())
				if s.corruptM2Sig {
					accSig[0] ^= 0xff
				}
				m2ID := s.accessoryID
				if s.wrongM2ID {
					m2ID = "FF:EE:DD:CC:BB:AA"
				}

				sub := encodeTLV8(
					tlvItem{Tag: tlvIdentifier, Val: []byte(m2ID)},
					tlvItem{Tag: tlvSignature, Val: accSig},
				)
				encM2, _ := hapSeal(pvSessionKey, hapNonceString("PV-Msg02"), sub, nil)
				resp := encodeTLV8(
					tlvItem{Tag: tlvState, Val: []byte{0x02}},
					tlvItem{Tag: tlvPublicKey, Val: pvAccEphPub},
					tlvItem{Tag: tlvEncryptedData, Val: encM2},
				)
				if err := writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp); err != nil {
					return
				}
			case 0x03:
				plain, err := hapOpen(pvSessionKey, hapNonceString("PV-Msg03"), tlvs[tlvEncryptedData], nil)
				if err != nil {
					return
				}
				sub, err := decodeTLV8(plain)
				if err != nil {
					return
				}
				iosID := string(sub[tlvIdentifier])
				iosSig := sub[tlvSignature]
				s.mu.Lock()
				iosPub, ok := s.paired[iosID]
				s.mu.Unlock()
				if !ok {
					resp := encodeTLV8(
						tlvItem{Tag: tlvState, Val: []byte{0x04}},
						tlvItem{Tag: tlvError, Val: []byte{tlvErrAuthentication}},
					)
					_ = writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp)
					return
				}
				var iosInfo bytes.Buffer
				iosInfo.Write(pvCliEphPub)
				iosInfo.WriteString(iosID)
				iosInfo.Write(pvAccEphPub)
				if !ed25519.Verify(iosPub, iosInfo.Bytes(), iosSig) {
					return
				}
				resp := encodeTLV8(tlvItem{Tag: tlvState, Val: []byte{0x04}})
				if err := writeHTTPResp(raw, http.StatusOK, "application/pairing+tlv8", resp); err != nil {
					return
				}
				// Upgrade socket to encrypted HAP session (server writeKey == client readKey).
				writeKey, _ := hkdfSHA512(pvShared, []byte("Control-Salt"), []byte("Control-Read-Encryption-Key"))
				readKey, _ := hkdfSHA512(pvShared, []byte("Control-Salt"), []byte("Control-Write-Encryption-Key"))
				sess := newHAPSessionConn(raw, writeKey, readKey)
				s.mu.Lock()
				s.subConns[sess] = true
				s.mu.Unlock()
				defer func() {
					s.mu.Lock()
					delete(s.subConns, sess)
					s.mu.Unlock()
				}()
				s.serveEncrypted(sess)
				return
			}
		default:
			_ = method
			return
		}
	}
}

func (s *fakeHAPServer) serveEncrypted(sess *hapSessionConn) {
	br := bufio.NewReader(sess)
	for {
		method, path, body, err := readServerHTTPRequest(br)
		if err != nil {
			return
		}
		switch {
		case method == http.MethodGet && path == "/accessories":
			s.mu.Lock()
			payload, _ := json.Marshal(struct {
				Accessories []Accessory `json:"accessories"`
			}{Accessories: s.accessories})
			s.mu.Unlock()
			if err := writeHTTPResp(sess, http.StatusOK, "application/hap+json", payload); err != nil {
				return
			}
		case method == http.MethodGet && strings.HasPrefix(path, "/characteristics?id="):
			q := strings.TrimPrefix(path, "/characteristics?id=")
			var out []CharValue
			s.mu.Lock()
			for part := range strings.SplitSeq(q, ",") {
				segs := strings.Split(part, ".")
				if len(segs) != 2 {
					continue
				}
				aid, _ := strconv.Atoi(segs[0])
				iid, _ := strconv.Atoi(segs[1])
				out = append(out, CharValue{AID: aid, IID: iid, Value: s.values[CharID{AID: aid, IID: iid}]})
			}
			s.mu.Unlock()
			payload, _ := json.Marshal(struct {
				Characteristics []CharValue `json:"characteristics"`
			}{Characteristics: out})
			if err := writeHTTPResp(sess, http.StatusOK, "application/hap+json", payload); err != nil {
				return
			}
		case method == http.MethodPut && path == "/characteristics":
			var req struct {
				Characteristics []CharValue `json:"characteristics"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				return
			}
			s.mu.Lock()
			for _, ch := range req.Characteristics {
				if ch.Value != nil {
					s.values[CharID{AID: ch.AID, IID: ch.IID}] = ch.Value
					s.puts = append(s.puts, ch)
				}
			}
			s.mu.Unlock()
			if err := writeHTTPResp(sess, http.StatusNoContent, "", nil); err != nil {
				return
			}
		case method == http.MethodPost && path == "/pairings":
			tlvs, err := decodeTLV8(body)
			if err != nil {
				return
			}
			var items []tlvItem
			items = append(items, tlvItem{Tag: tlvState, Val: []byte{0x02}})
			s.mu.Lock()
			errByte := s.pairingsErrByte
			if errByte == 0 && len(tlvs[tlvMethod]) > 0 && tlvs[tlvMethod][0] == methodRemovePairing {
				id := string(tlvs[tlvIdentifier])
				delete(s.paired, id)
				s.removedPairings = append(s.removedPairings, id)
			}
			s.mu.Unlock()
			if errByte != 0 {
				items = append(items, tlvItem{Tag: tlvError, Val: []byte{errByte}})
			}
			if err := writeHTTPResp(sess, http.StatusOK, "application/pairing+tlv8", encodeTLV8(items...)); err != nil {
				return
			}
		default:
			if err := writeHTTPResp(sess, http.StatusNotFound, "", nil); err != nil {
				return
			}
		}
	}
}

func ecobeeFixtureAccessories() []Accessory {
	return []Accessory{
		{
			AID: 1,
			Services: []Service{
				{
					IID:  1,
					Type: "3E",
					Characteristics: []Characteristic{
						{IID: 2, Type: "23", Perms: []string{"pr"}, Format: "string", Value: "Downstairs"},
						{IID: 3, Type: "20", Perms: []string{"pr"}, Format: "string", Value: "ecobee Inc."},
						{IID: 4, Type: "30", Perms: []string{"pr"}, Format: "string", Value: "521999999999"},
						{IID: 5, Type: "21", Perms: []string{"pr"}, Format: "string", Value: "ecobee3"},
						{IID: 6, Type: "14", Perms: []string{"pw"}, Format: "bool"},
						{IID: 8, Type: "52", Perms: []string{"pr"}, Format: "string", Value: "4.7.5.352"},
					},
				},
				{
					IID:     16,
					Type:    "4A",
					Primary: true,
					Characteristics: []Characteristic{
						{IID: 17, Type: "F", Perms: []string{"pr", "ev"}, Format: "uint8", Value: 1},
						{IID: 18, Type: "33", Perms: []string{"pr", "pw", "ev"}, Format: "uint8", Value: 1},
						{IID: 19, Type: "11", Perms: []string{"pr", "ev"}, Format: "float", Unit: "celsius", Value: 21.5},
						{IID: 20, Type: "35", Perms: []string{"pr", "pw", "ev"}, Format: "float", Unit: "celsius", MinValue: new(7.2), MaxValue: new(33.3), MinStep: new(0.1), Value: 22.0},
						{IID: 21, Type: "36", Perms: []string{"pr", "pw", "ev"}, Format: "uint8", Value: 1},
						{IID: 22, Type: "D", Perms: []string{"pr", "pw", "ev"}, Format: "float", Unit: "celsius", Value: 24.4},
						{IID: 23, Type: "12", Perms: []string{"pr", "pw", "ev"}, Format: "float", Unit: "celsius", Value: 20.0},
						{IID: 24, Type: "10", Perms: []string{"pr", "ev"}, Format: "float", Unit: "percentage", Value: 45.0},
						{IID: 27, Type: "23", Perms: []string{"pr"}, Format: "string", Value: "Downstairs"},
						{IID: 33, Type: CharVendorEcobeeCurrentMode, Perms: []string{"pr", "ev"}, Format: "uint8", Value: 0},
						{IID: 40, Type: CharVendorEcobeeSetHoldSched, Perms: []string{"pw"}, Format: "uint8"},
						{IID: 48, Type: CharVendorEcobeeClearHold, Perms: []string{"pw"}, Format: "bool"},
					},
				},
			},
		},
		{
			AID: 2,
			Services: []Service{
				{
					IID:  1,
					Type: "3E",
					Characteristics: []Characteristic{
						{IID: 2, Type: "23", Perms: []string{"pr"}, Format: "string", Value: "Bedroom Sensor"},
						{IID: 3, Type: "20", Perms: []string{"pr"}, Format: "string", Value: "ecobee Inc."},
						{IID: 4, Type: "30", Perms: []string{"pr"}, Format: "string", Value: "RS-0001"},
						{IID: 5, Type: "21", Perms: []string{"pr"}, Format: "string", Value: "SmartSensor"},
					},
				},
				{
					IID:  10,
					Type: "8A",
					Characteristics: []Characteristic{
						{IID: 11, Type: "11", Perms: []string{"pr", "ev"}, Format: "float", Unit: "celsius", Value: 19.5},
						{IID: 12, Type: "23", Perms: []string{"pr"}, Format: "string", Value: "Bedroom Sensor"},
					},
				},
				{
					IID:  20,
					Type: "86",
					Characteristics: []Characteristic{
						{IID: 21, Type: "71", Perms: []string{"pr", "ev"}, Format: "uint8", Value: 0},
						{IID: 22, Type: "23", Perms: []string{"pr"}, Format: "string", Value: "Bedroom Occupancy"},
					},
				},
				{
					IID:  30,
					Type: "96",
					Characteristics: []Characteristic{
						{IID: 31, Type: "68", Perms: []string{"pr", "ev"}, Format: "uint8", Value: 88},
						{IID: 32, Type: "79", Perms: []string{"pr", "ev"}, Format: "uint8", Value: 0},
					},
				},
			},
		},
	}
}

func TestTLV8RoundTrip(t *testing.T) {
	bigVal := bytes.Repeat([]byte{0xAB}, 400)
	encoded := encodeTLV8(
		tlvItem{Tag: tlvState, Val: []byte{0x03}},
		tlvItem{Tag: tlvPublicKey, Val: bigVal},
	)
	decoded, err := decodeTLV8(encoded)
	if err != nil {
		t.Fatalf("decodeTLV8: %v", err)
	}
	if !bytes.Equal(decoded[tlvState], []byte{0x03}) {
		t.Fatalf("state = %x, want 03", decoded[tlvState])
	}
	if !bytes.Equal(decoded[tlvPublicKey], bigVal) {
		t.Fatalf("pubkey len = %d, want %d", len(decoded[tlvPublicKey]), len(bigVal))
	}
}

func TestPairSetupAndVerify(t *testing.T) {
	srv := newFakeHAPServer(t, "123-45-678", ecobeeFixtureAccessories())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pairing, err := PairSetup(ctx, srv.host, srv.port, "123-45-678")
	if err != nil {
		t.Fatalf("PairSetup: %v", err)
	}
	if pairing.AccessoryPairingID != srv.accessoryID {
		t.Fatalf("AccessoryPairingID = %q, want %q", pairing.AccessoryPairingID, srv.accessoryID)
	}

	client, err := dialHAP(ctx, pairing, nil)
	if err != nil {
		t.Fatalf("dialHAP: %v", err)
	}
	defer func() { _ = client.Close() }()

	accs, err := client.GetAccessories(ctx)
	if err != nil {
		t.Fatalf("GetAccessories: %v", err)
	}
	if len(accs) != 2 {
		t.Fatalf("len(accs) = %d, want 2", len(accs))
	}
}

func TestThermostatAndBridgedSensorEndToEnd(t *testing.T) {
	srv := newFakeHAPServer(t, "111-22-333", ecobeeFixtureAccessories())

	configDir := t.TempDir()
	hass := core.New(core.Options{ConfigDir: configDir})
	ce := configentries.New(hass, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatalf("ce.Load: %v", err)
	}
	reg := registry.New(hass, registry.Options{ConfigEntries: ce})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(hass, reg, entity.Options{})
	climate.Setup(em)
	sensor.Setup(em)
	binarysensor.Setup(em)
	selectent.Setup(em)
	button.Setup(em)

	ce.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	Setup(Options{
		Hass:             hass,
		Entries:          ce,
		Entities:         em,
		Reg:              reg,
		PollInterval:     500 * time.Millisecond,
		ReconnectBackoff: 50 * time.Millisecond,
	})
	hass.Start()
	t.Cleanup(func() { hass.Stop(context.Background()) })

	// Run config flow (user step) to pair and set up entry.
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("flow init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		"host", srv.host,
		"port", strconv.Itoa(srv.port),
		"pairing_code", "111-22-333",
	))
	if err != nil {
		t.Fatalf("flow configure: %v", err)
	}
	if res.Type != "create_entry" {
		t.Fatalf("flow result type = %q, want create_entry (errors=%v)", res.Type, res.Errors)
	}

	// Verify both devices exist in device registry with HA's exact identifiers and ViaDevice link.
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	entryID := entries[0].EntryID
	hkid := srv.accessoryID
	d1 := reg.Devices.GetDeviceByIdentifier([2]string{IdentifierAccessoryID, hkid + ":aid:1"}, entryID)
	d2 := reg.Devices.GetDeviceByIdentifier([2]string{IdentifierAccessoryID, hkid + ":aid:2"}, entryID)
	if d1 == nil || d2 == nil {
		t.Fatalf("expected both thermostat (aid:1) and bridged sensor (aid:2) devices; got d1=%v d2=%v", d1, d2)
	}
	if d2.ViaDeviceID == nil || *d2.ViaDeviceID != d1.ID {
		t.Fatalf("bridged sensor ViaDeviceID = %v, want %q", d2.ViaDeviceID, d1.ID)
	}

	// Find entities by unique_id.
	findEntity := func(domain, uniqueID string) string {
		t.Helper()
		id := reg.Entities.GetEntityID(domain, Domain, uniqueID)
		if id == "" {
			t.Fatalf("entity not found for %s / %s", domain, uniqueID)
		}
		return id
	}

	climateID := findEntity(climate.Domain, hkid+"_1_16")
	remoteTempID := findEntity(sensor.Domain, hkid+"_2_10")
	remoteOccID := findEntity(binarysensor.Domain, hkid+"_2_20")
	remoteBattID := findEntity(sensor.Domain, hkid+"_2_30")
	ecobeeModeID := findEntity(selectent.Domain, hkid+"_1_16_33")
	clearHoldID := findEntity(button.Domain, hkid+"_1_16_48")

	if st := hass.States.Get(climateID); st == nil || st.State != climate.HVACHeat {
		t.Fatalf("climate state = %v, want %q", st, climate.HVACHeat)
	}
	if st := hass.States.Get(remoteTempID); st == nil || st.State != "19.5" {
		t.Fatalf("remote temp state = %v, want 19.5", st)
	}
	if st := hass.States.Get(remoteOccID); st == nil || st.State != "off" {
		t.Fatalf("remote occupancy state = %v, want off", st)
	}
	if st := hass.States.Get(remoteBattID); st == nil || st.State != "88" {
		t.Fatalf("remote battery state = %v, want 88", st)
	}
	if st := hass.States.Get(ecobeeModeID); st == nil || st.State != "home" {
		t.Fatalf("ecobee mode state = %v, want home", st)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Call climate.set_temperature and verify PUT /characteristics.
	if _, err := hass.Services.Call(ctx, climate.Domain, climate.ServiceSetTemperature,
		pyval.DictOf("entity_id", climateID, "temperature", 23.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_temperature: %v", err)
	}
	// Call select.select_option (Ecobee mode -> away -> writes iid 40 = 2).
	if _, err := hass.Services.Call(ctx, selectent.Domain, "select_option",
		pyval.DictOf("entity_id", ecobeeModeID, "option", "away"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("select.select_option: %v", err)
	}
	// Call button.press (Ecobee clear hold -> writes false then true to iid 48).
	if _, err := hass.Services.Call(ctx, button.Domain, "press",
		pyval.DictOf("entity_id", clearHoldID), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press: %v", err)
	}

	puts := srv.recordedPuts()
	foundTemp, foundMode, clearFalse, clearTrue := false, false, false, false
	for _, p := range puts {
		if p.AID == 1 && p.IID == 20 {
			if f, ok := toFloat64(p.Value); ok && f == 23.0 {
				foundTemp = true
			}
		}
		if p.AID == 1 && p.IID == 40 {
			if i, ok := toInt(p.Value); ok && i == 2 {
				foundMode = true
			}
		}
		if p.AID == 1 && p.IID == 48 {
			if b, ok := toBool(p.Value); ok {
				if !b {
					clearFalse = true
				} else if clearFalse {
					clearTrue = true
				}
			}
		}
	}
	if !foundTemp || !foundMode || !clearFalse || !clearTrue {
		t.Fatalf("unexpected puts: %+v (temp=%v mode=%v clearFalse=%v clearTrue=%v)",
			puts, foundTemp, foundMode, clearFalse, clearTrue)
	}

	// Push an EVENT/1.0 notification from the fake accessory for the bridged sensor.
	srv.pushEvent([]CharValue{
		{AID: 2, IID: 11, Value: 20.8},
		{AID: 2, IID: 21, Value: 1},
	})

	waitForState := func(entityID, want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if st := hass.States.Get(entityID); st != nil && st.State == want {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s == %q (got %v)", entityID, want, hass.States.Get(entityID))
	}

	waitForState(remoteTempID, "20.8")
	waitForState(remoteOccID, "on")

	// Drop connection and verify unavailable -> automatic reconnect -> available.
	// Subscribe to state_changed before dropping so a fast reconnect cannot be missed by polling.
	stateCh := make(chan string, 16)
	unsubState, err := hass.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if id, _ := ev.Data.GetStr("entity_id"); id != remoteOccID {
			return
		}
		if ns, ok := ev.Data.GetStr("new_state"); ok {
			if st, ok := ns.(*core.State); ok {
				select {
				case stateCh <- st.State:
				default:
				}
			}
		}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubState()
	srv.dropAllClients()
	waitEventState := func(want string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case got := <-stateCh:
				if got == want {
					return
				}
			case <-timeout:
				t.Fatalf("timed out waiting for %s state_changed == %q (current %v)", remoteOccID, want, hass.States.Get(remoteOccID))
			}
		}
	}
	waitEventState("unavailable")
	waitEventState("on")

	// Cleanly unload config entry.
	if _, err := ce.Unload(ctx, entryID); err != nil {
		t.Fatalf("unload: %v", err)
	}
}

func TestHAPAuthRejections(t *testing.T) {
	ctx := context.Background()

	t.Run("PairSetup wrong PIN", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		if _, err := PairSetup(ctx, srv.host, srv.port, "000-00-000"); err == nil {
			t.Fatal("expected PairSetup error for wrong PIN")
		}
	})

	t.Run("PairSetup M4 SRP proof mismatch", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		srv.corruptM4Proof = true
		if _, err := PairSetup(ctx, srv.host, srv.port, "123-45-678"); err == nil || !strings.Contains(err.Error(), "SRP proof mismatch") {
			t.Fatalf("expected SRP proof mismatch error, got %v", err)
		}
	})

	t.Run("PairSetup M6 bad signature", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		srv.corruptM6Sig = true
		if _, err := PairSetup(ctx, srv.host, srv.port, "123-45-678"); err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("expected M6 signature error, got %v", err)
		}
	})

	t.Run("dialHAP M2 bad signature", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		pd, err := PairSetup(ctx, srv.host, srv.port, "123-45-678")
		if err != nil {
			t.Fatal(err)
		}
		srv.corruptM2Sig = true
		if _, err := dialHAP(ctx, pd, nil); err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("expected M2 signature error, got %v", err)
		}
	})

	t.Run("dialHAP M2 wrong accessory ID", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		pd, err := PairSetup(ctx, srv.host, srv.port, "123-45-678")
		if err != nil {
			t.Fatal(err)
		}
		srv.wrongM2ID = true
		if _, err := dialHAP(ctx, pd, nil); err == nil || !strings.Contains(err.Error(), "accessory ID mismatch") {
			t.Fatalf("expected M2 accessory ID mismatch error, got %v", err)
		}
	})
}

func TestRemovePairing(t *testing.T) {
	ctx := context.Background()

	t.Run("success removes pairing on accessory", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		pd, err := PairSetup(ctx, srv.host, srv.port, "123-45-678")
		if err != nil {
			t.Fatal(err)
		}
		cli, err := dialHAP(ctx, pd, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cli.Close() }()
		if err := cli.RemovePairing(ctx, pd.IOSPairingID); err != nil {
			t.Fatalf("RemovePairing: %v", err)
		}
		srv.mu.Lock()
		got := append([]string(nil), srv.removedPairings...)
		_, stillPaired := srv.paired[pd.IOSPairingID]
		srv.mu.Unlock()
		if len(got) != 1 || got[0] != pd.IOSPairingID || stillPaired {
			t.Fatalf("removed=%v stillPaired=%v", got, stillPaired)
		}
	})

	t.Run("TLV error propagates", func(t *testing.T) {
		srv := newFakeHAPServer(t, "123-45-678", nil)
		pd, err := PairSetup(ctx, srv.host, srv.port, "123-45-678")
		if err != nil {
			t.Fatal(err)
		}
		srv.pairingsErrByte = tlvErrAuthentication
		cli, err := dialHAP(ctx, pd, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cli.Close() }()
		if err := cli.RemovePairing(ctx, pd.IOSPairingID); err == nil || !strings.Contains(err.Error(), "0x02") {
			t.Fatalf("expected TLV auth error 0x02, got %v", err)
		}
	})
}
