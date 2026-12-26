package engine

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"proxyswarm/node/internal/pb"
	"strings"
	"testing"
	"time"

	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
)

const xhttpTestUUID = "b831381d-6324-4d53-ad4f-8cda48b30811"

// The `extra` query parameter the manager puts into vless:// links for XHTTP
// (manager/src/services/link_builder.rs). Kept in sync manually.
const xhttpTestLinkExtra = `{"scMaxEachPostBytes":"1000000","scMinPostsIntervalMs":"30","xPaddingBytes":"100-1000","xmux":{"cMaxReuseTimes":"0","hMaxRequestTimes":"600-900","hMaxReusableSecs":"1800-3000","maxConcurrency":"16-32","maxConnections":"0"}}`

func xhttpTestFreePort(t *testing.T) int32 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return int32(l.Addr().(*net.TCPAddr).Port)
}

func xhttpTestSelfSignedPEM(t *testing.T, host string) (certPEMOut string, keyPEMOut string, pinSha256 string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	sum := sha256.Sum256(der)
	return string(certPEM), string(keyPEM), hex.EncodeToString(sum[:])
}

func xhttpTestRealityKeys(t *testing.T) (string, string) {
	t.Helper()
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(priv.Bytes()), enc.EncodeToString(priv.PublicKey().Bytes())
}

// xhttpTestSocksGet performs an HTTP GET to target through a SOCKS5 proxy.
func xhttpTestSocksGet(socksPort int32, target string) (string, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", socksPort), 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return "", err
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return "", fmt.Errorf("socks greeting: %w", err)
	}
	host, portStr, _ := net.SplitHostPort(target)
	var port uint16
	fmt.Sscanf(portStr, "%d", &port)
	ip := net.ParseIP(host).To4()
	req := []byte{5, 1, 0, 1}
	req = append(req, ip...)
	req = binary.BigEndian.AppendUint16(req, port)
	if _, err := conn.Write(req); err != nil {
		return "", err
	}
	resp := make([]byte, 10)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return "", fmt.Errorf("socks connect: %w", err)
	}
	if resp[1] != 0 {
		return "", fmt.Errorf("socks connect failed: %d", resp[1])
	}
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", target); err != nil {
		return "", err
	}
	httpResp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return "", fmt.Errorf("read http response: %w", err)
	}
	defer httpResp.Body.Close()
	body, err := io.ReadAll(httpResp.Body)
	return string(body), err
}

type xhttpTestCase struct {
	name     string
	security pb.SecurityMode
	flow     string
	// clientALPN is only used by the link-client test.
	clientALPN []string
	// outMode/outExtra are only used by the own-outbound test.
	outMode  string
	outExtra string
}

func xhttpTestCases() []xhttpTestCase {
	return []xhttpTestCase{
		{name: "none", security: pb.SecurityMode_NONE},
		{name: "tls", security: pb.SecurityMode_TLS},
		{name: "tls-client-alpn-h3-h2-h1", security: pb.SecurityMode_TLS, clientALPN: []string{"h3", "h2", "http/1.1"}},
		{name: "tls-client-alpn-h1", security: pb.SecurityMode_TLS, clientALPN: []string{"http/1.1"}},
		{name: "reality", security: pb.SecurityMode_REALITY},
		{name: "tls-vision-configured", security: pb.SecurityMode_TLS, flow: "xtls-rprx-vision"},
		{name: "reality-vision-configured", security: pb.SecurityMode_REALITY, flow: "xtls-rprx-vision"},
	}
}

type xhttpTestEnv struct {
	target      string
	serverPort  int32
	serverName  string
	publicKey   string
	shortID     string
	certs       *CertificatesManager
	certPin     string
	realityDest string
}

func newXHTTPTestEnv(t *testing.T) *xhttpTestEnv {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "xhttp-ok")
	}))
	t.Cleanup(backend.Close)

	// REALITY "dest": any TLS 1.3 server.
	realityDest := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	realityDest.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	realityDest.StartTLS()
	t.Cleanup(realityDest.Close)

	t.Setenv("PS_NODE_DATA_DIR", t.TempDir())
	certPEM, keyPEM, pin := xhttpTestSelfSignedPEM(t, "xhttp.test")
	certs := NewCertificatesManager()
	if err := certs.Sync([]*pb.CertificateConfig{{
		Name: "test-cert",
		Kind: &pb.CertificateConfig_Custom{Custom: &pb.CustomCertificateConfig{CertificatePem: certPEM, KeyPem: keyPEM}},
	}}, nil); err != nil {
		t.Fatal(err)
	}

	return &xhttpTestEnv{
		target:      strings.TrimPrefix(backend.URL, "http://"),
		serverPort:  xhttpTestFreePort(t),
		serverName:  "xhttp.test",
		shortID:     "abcd",
		certs:       certs,
		certPin:     pin,
		realityDest: strings.TrimPrefix(realityDest.URL, "https://"),
	}
}

func (env *xhttpTestEnv) startServer(t *testing.T, tc xhttpTestCase) (privateKey string) {
	t.Helper()
	vless := &pb.VlessConfig{
		Flow:         tc.flow,
		Security:     tc.security,
		Transmission: "XHTTP",
	}
	switch tc.security {
	case pb.SecurityMode_TLS:
		vless.Tls = &pb.TLSConfig{Enabled: true, ServerName: env.serverName, CertificateName: "test-cert"}
	case pb.SecurityMode_REALITY:
		priv, pub := xhttpTestRealityKeys(t)
		env.publicKey = pub
		privateKey = priv
		vless.Reality = &pb.VlessRealityConfig{
			Dest:       env.realityDest,
			PrivateKey: priv,
			ShortId:    []string{env.shortID},
			Sni:        env.serverName,
			Utls:       "chrome",
		}
	}
	inbound := &pb.InboundConfig{
		Name:     "vless-xhttp-in",
		Listen:   "127.0.0.1",
		Port:     env.serverPort,
		Protocol: &pb.InboundConfig_Vless{Vless: vless},
		Accounts: []*pb.Account{{Id: "user@test", Token: xhttpTestUUID}},
	}
	server := NewXrayEngine("xhttp-server")
	if err := server.UpdateConfig(context.Background(), []*pb.InboundConfig{inbound}, nil, nil, nil, env.certs); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() { _ = server.Stop(context.Background()) })
	return privateKey
}

// TestXrayXHTTPEndToEndOwnOutbound runs traffic through a ProxySwarm XHTTP
// inbound using a ProxySwarm-generated VLESS XHTTP outbound as the client.
func TestXrayXHTTPEndToEndOwnOutbound(t *testing.T) {
	cases := append(xhttpTestCases(),
		xhttpTestCase{name: "tls-mode-packet-up", security: pb.SecurityMode_TLS, outMode: "packet-up"},
		xhttpTestCase{name: "tls-mode-stream-one", security: pb.SecurityMode_TLS, outMode: "stream-one"},
		xhttpTestCase{name: "none-mode-stream-up", security: pb.SecurityMode_NONE, outMode: "stream-up"},
		xhttpTestCase{name: "reality-extra", security: pb.SecurityMode_REALITY, outExtra: xhttpTestLinkExtra},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newXHTTPTestEnv(t)
			env.startServer(t, tc)

			outVless := &pb.VlessOutboundConfig{
				Server:       "127.0.0.1",
				Port:         env.serverPort,
				Uuid:         xhttpTestUUID,
				Flow:         tc.flow,
				Security:     tc.security,
				Transmission: "XHTTP",
				XhttpMode:    tc.outMode,
				XhttpExtra:   tc.outExtra,
			}
			switch tc.security {
			case pb.SecurityMode_TLS:
				outVless.Tls = &pb.TLSConfig{Enabled: true, ServerName: env.serverName}
				outVless.TlsPinnedPeerCertSha256 = env.certPin
			case pb.SecurityMode_REALITY:
				outVless.Reality = &pb.VlessRealityConfig{
					PublicKey: env.publicKey,
					ShortId:   []string{env.shortID},
					Sni:       env.serverName,
					Utls:      "chrome",
				}
			}
			socksPort := xhttpTestFreePort(t)
			client := NewXrayEngine("xhttp-client")
			err := client.UpdateConfig(context.Background(),
				[]*pb.InboundConfig{{
					Name:     "socks-in",
					Listen:   "127.0.0.1",
					Port:     socksPort,
					Protocol: &pb.InboundConfig_Socks5{Socks5: &pb.Socks5InboundConfig{}},
				}},
				[]*pb.OutboundConfig{{
					Tag:      "vless-out",
					Type:     pb.OutboundType_VLESS,
					Settings: &pb.OutboundConfig_Vless{Vless: outVless},
				}},
				nil, nil, env.certs)
			if err != nil {
				t.Fatalf("start client: %v", err)
			}
			t.Cleanup(func() { _ = client.Stop(context.Background()) })

			body, err := xhttpTestSocksGet(socksPort, env.target)
			if err != nil {
				t.Fatalf("request through xhttp failed: %v", err)
			}
			if body != "xhttp-ok" {
				t.Fatalf("unexpected body %q", body)
			}
		})
	}
}

// TestXrayXHTTPEndToEndLinkClient emulates a third-party Xray client
// (v2rayN, v2rayNG, Happ, ...) that imports the vless:// link produced by
// the manager: type=xhttp, mode=auto, extra=<json>, no path, no alpn.
func TestXrayXHTTPEndToEndLinkClient(t *testing.T) {
	for _, tc := range xhttpTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			env := newXHTTPTestEnv(t)
			env.startServer(t, tc)

			// Link builder never emits flow for non-RAW transports.
			stream := map[string]any{
				"network": "xhttp",
				"xhttpSettings": map[string]any{
					"path":  "/",
					"mode":  "auto",
					"extra": json.RawMessage(xhttpTestLinkExtra),
				},
			}
			switch tc.security {
			case pb.SecurityMode_TLS:
				stream["security"] = "tls"
				tlsSettings := map[string]any{
					"serverName":           env.serverName,
					"pinnedPeerCertSha256": env.certPin,
					"fingerprint":          "chrome",
				}
				if len(tc.clientALPN) > 0 {
					tlsSettings["alpn"] = tc.clientALPN
				}
				if len(tc.clientALPN) == 1 && tc.clientALPN[0] == "http/1.1" {
					// uTLS fingerprints (Xray's default is "chrome") always
					// offer h2, so an HTTP/1.1-only XHTTP client has to use
					// the Go TLS stack.
					tlsSettings["fingerprint"] = "unsafe"
				}
				stream["tlsSettings"] = tlsSettings
			case pb.SecurityMode_REALITY:
				stream["security"] = "reality"
				stream["realitySettings"] = map[string]any{
					"serverName":  env.serverName,
					"fingerprint": "chrome",
					"publicKey":   env.publicKey,
					"shortId":     env.shortID,
				}
			}
			socksPort := xhttpTestFreePort(t)
			cfg := map[string]any{
				"log": map[string]any{"loglevel": "warning"},
				"inbounds": []any{map[string]any{
					"listen": "127.0.0.1", "port": socksPort, "protocol": "socks",
					"settings": map[string]any{"auth": "noauth"},
				}},
				"outbounds": []any{map[string]any{
					"protocol": "vless",
					"settings": map[string]any{"vnext": []any{map[string]any{
						"address": "127.0.0.1", "port": env.serverPort,
						"users": []any{map[string]any{"id": xhttpTestUUID, "encryption": "none"}},
					}}},
					"streamSettings": stream,
				}},
			}
			raw, _ := json.Marshal(cfg)
			parsed := &conf.Config{}
			if err := json.Unmarshal(raw, parsed); err != nil {
				t.Fatalf("decode client config: %v", err)
			}
			built, err := parsed.Build()
			if err != nil {
				t.Fatalf("build client config: %v", err)
			}
			instance, err := core.New(built)
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			if err := instance.Start(); err != nil {
				t.Fatalf("start client: %v", err)
			}
			t.Cleanup(func() { _ = instance.Close() })

			body, err := xhttpTestSocksGet(socksPort, env.target)
			if err != nil {
				t.Fatalf("request through xhttp failed: %v", err)
			}
			if body != "xhttp-ok" {
				t.Fatalf("unexpected body %q", body)
			}
		})
	}
}

func TestXrayVlessFlowAndStreamHelpers(t *testing.T) {
	cases := []struct {
		transmission, flow, wantIn, wantOut string
	}{
		{"TCP", "xtls-rprx-vision", "xtls-rprx-vision", "xtls-rprx-vision"},
		{"TCP", "xtls-rprx-vision-udp443", "xtls-rprx-vision", "xtls-rprx-vision-udp443"},
		{"XHTTP", "xtls-rprx-vision", "", ""},
		{"SplitHTTP", "xtls-rprx-vision", "", ""},
		{"WebSocket", "xtls-rprx-vision", "", ""},
		{"TCP", "", "", ""},
	}
	for _, c := range cases {
		if got := xrayVlessInboundFlow(c.transmission, c.flow); got != c.wantIn {
			t.Errorf("inbound flow(%q,%q)=%q want %q", c.transmission, c.flow, got, c.wantIn)
		}
		if got := xrayVlessOutboundFlow(c.transmission, c.flow); got != c.wantOut {
			t.Errorf("outbound flow(%q,%q)=%q want %q", c.transmission, c.flow, got, c.wantOut)
		}
	}

	stream := xrayVlessStreamConfig("XHTTP")
	if stream.XHTTPSettings == nil || stream.XHTTPSettings.Path != "/" || stream.XHTTPSettings.Mode != "auto" {
		t.Fatalf("unexpected xhttp settings: %+v", stream.XHTTPSettings)
	}
	if xrayVlessStreamConfig("TCP").XHTTPSettings != nil {
		t.Fatal("tcp must not carry xhttp settings")
	}
	if got := firstRealityShortID([]string{"", " ab ", "cd"}); got != "ab" {
		t.Fatalf("firstRealityShortID=%q", got)
	}
}

func TestXrayVlessTLSOutboundBuildsWithoutAllowInsecure(t *testing.T) {
	e := NewXrayEngine("test")
	_, err := e.convertToConfig(
		[]*pb.InboundConfig{{
			Name: "socks-in", Listen: "127.0.0.1", Port: 1080,
			Protocol: &pb.InboundConfig_Socks5{Socks5: &pb.Socks5InboundConfig{}},
		}},
		[]*pb.OutboundConfig{{
			Tag:  "vless-out",
			Type: pb.OutboundType_VLESS,
			Settings: &pb.OutboundConfig_Vless{Vless: &pb.VlessOutboundConfig{
				Server: "example.com", Port: 443, Uuid: xhttpTestUUID,
				Security: pb.SecurityMode_TLS, Transmission: "XHTTP",
				Tls: &pb.TLSConfig{Enabled: true, ServerName: "example.com"},
			}},
		}},
		nil, nil, nil, 10085)
	if err != nil {
		t.Fatalf("config with VLESS TLS outbound must build: %v", err)
	}
}
