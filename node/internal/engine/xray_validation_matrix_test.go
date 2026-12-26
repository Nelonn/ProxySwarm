package engine

import (
	"fmt"
	"proxyswarm/node/internal/pb"
	"strings"
	"testing"

	"github.com/xtls/xray-core/core"
)

// The invariant guarded here: whatever validateXrayConfig accepts, Xray must
// be able to build and instantiate. A new transmission, flow or option that
// slips past validation and breaks Xray fails this test.

var matrixTransmissions = []string{"", "TCP", "TCP (RAW)", "gRPC", "WebSocket", "mKCP", "HttpUpgrade", "SplitHTTP", "XHTTP", "HTTP", "QUIC", "bogus"}
var matrixSecurities = []pb.SecurityMode{pb.SecurityMode_NONE, pb.SecurityMode_TLS, pb.SecurityMode_REALITY}
var matrixFlows = []string{"", "xtls-rprx-vision", "xtls-rprx-vision-udp443", "xtls-rprx-direct"}

func matrixInstantiate(t *testing.T, inbounds []*pb.InboundConfig, outbounds []*pb.OutboundConfig, certs *CertificatesManager) error {
	t.Helper()
	e := NewXrayEngine("matrix")
	config, err := e.convertToConfig(inbounds, outbounds, nil, nil, certs, 10085)
	if err != nil {
		return err
	}
	instance, err := core.New(config)
	if err != nil {
		return err
	}
	return instance.Close()
}

func TestXrayValidationMatrixInbounds(t *testing.T) {
	env := newXHTTPTestEnv(t)
	priv, _ := xhttpTestRealityKeys(t)
	accepted := 0
	for _, transmission := range matrixTransmissions {
		for _, security := range matrixSecurities {
			for _, flow := range matrixFlows {
				name := fmt.Sprintf("%s/%v/%s", transmission, security, flow)
				vless := &pb.VlessConfig{Flow: flow, Security: security, Transmission: transmission}
				switch security {
				case pb.SecurityMode_TLS:
					vless.Tls = &pb.TLSConfig{Enabled: true, ServerName: env.serverName, CertificateName: "test-cert"}
				case pb.SecurityMode_REALITY:
					vless.Reality = &pb.VlessRealityConfig{Dest: env.realityDest, PrivateKey: priv, ShortId: []string{"abcd"}, Sni: env.serverName}
				}
				inbound := &pb.InboundConfig{
					Name: "in", Listen: "127.0.0.1", Port: 20000,
					Protocol: &pb.InboundConfig_Vless{Vless: vless},
					Accounts: []*pb.Account{{Id: "u", Token: xhttpTestUUID}},
				}
				verr := validateXrayConfig([]*pb.InboundConfig{inbound}, nil)
				if verr != nil {
					continue
				}
				accepted++
				if err := matrixInstantiate(t, []*pb.InboundConfig{inbound}, nil, env.certs); err != nil {
					t.Errorf("%s: accepted by validation but xray failed: %v", name, err)
				}
			}
		}
	}
	if accepted == 0 {
		t.Fatal("validation accepted nothing")
	}
}

func TestXrayValidationMatrixOutbounds(t *testing.T) {
	_, pub := xhttpTestRealityKeys(t)
	type xhttpOpt struct{ path, host, mode, extra string }
	xhttpOpts := []xhttpOpt{
		{},
		{path: "/custom", host: "cdn.example.com", mode: "packet-up"},
		{mode: "stream-one", extra: xhttpTestLinkExtra},
		{mode: "stream-up", extra: `{"xPaddingBytes":"0"}`},
		{mode: "bogus"},
		{path: "no-slash"},
		{extra: `not json`},
		{extra: `[1,2]`},
		{extra: `{"xmux":{"maxConnections":"2","maxConcurrency":"2"}}`},
		{extra: `{"headers":{"Host":"x"}}`},
		{mode: "stream-up", extra: `{"uplinkHTTPMethod":"GET"}`},
	}
	type tlsOpt struct{ pin, fp string }
	tlsOpts := []tlsOpt{
		{},
		{pin: strings.Repeat("ab", 32), fp: "firefox"},
		{pin: "zz"},
		{fp: "unsafe"},
		{fp: "nosuchbrowser"},
	}
	uuids := []string{xhttpTestUUID, "short-id", "this-is-not-a-uuid-and-is-too-long-for-v5", ""}
	accepted := 0
	for _, transmission := range matrixTransmissions {
		for _, security := range matrixSecurities {
			for _, flow := range matrixFlows {
				for _, xo := range xhttpOpts {
					for _, to := range tlsOpts {
						for _, id := range uuids {
							v := &pb.VlessOutboundConfig{
								Server: "example.com", Port: 443, Uuid: id,
								Flow: flow, Security: security, Transmission: transmission,
								XhttpPath: xo.path, XhttpHost: xo.host, XhttpMode: xo.mode, XhttpExtra: xo.extra,
								TlsPinnedPeerCertSha256: to.pin, TlsFingerprint: to.fp,
								Tls:     &pb.TLSConfig{Enabled: security == pb.SecurityMode_TLS, ServerName: "example.com"},
								Reality: &pb.VlessRealityConfig{PublicKey: pub, ShortId: []string{"abcd"}, Sni: "example.com", Utls: "chrome"},
							}
							outbound := &pb.OutboundConfig{Tag: "out", Type: pb.OutboundType_VLESS, Settings: &pb.OutboundConfig_Vless{Vless: v}}
							if validateXrayConfig(nil, []*pb.OutboundConfig{outbound}) != nil {
								continue
							}
							accepted++
							socks := &pb.InboundConfig{Name: "socks", Listen: "127.0.0.1", Port: 20001, Protocol: &pb.InboundConfig_Socks5{Socks5: &pb.Socks5InboundConfig{}}}
							if err := matrixInstantiate(t, []*pb.InboundConfig{socks}, []*pb.OutboundConfig{outbound}, nil); err != nil {
								t.Errorf("%s/%v/%s xhttp=%+v tls=%+v uuid=%q: accepted by validation but xray failed: %v",
									transmission, security, flow, xo, to, id, err)
							}
						}
					}
				}
			}
		}
	}
	if accepted == 0 {
		t.Fatal("validation accepted nothing")
	}
}

func TestXrayValidationRejectsKnownBreakage(t *testing.T) {
	_, pub := xhttpTestRealityKeys(t)
	bad := map[string]*pb.VlessOutboundConfig{
		"removed http transport": {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "HTTP"},
		"unknown transport":      {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "bogus"},
		"vision without tls":     {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "TCP", Flow: "xtls-rprx-vision"},
		"bad uuid":               {Server: "a", Port: 1, Uuid: "this-is-not-a-uuid-and-is-too-long-for-v5", Transmission: "TCP"},
		"bad port":               {Server: "a", Port: 0, Uuid: xhttpTestUUID, Transmission: "TCP"},
		"reality over ws":        {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "WebSocket", Security: pb.SecurityMode_REALITY, Reality: &pb.VlessRealityConfig{PublicKey: pub}},
		"reality bad key":        {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "XHTTP", Security: pb.SecurityMode_REALITY, Reality: &pb.VlessRealityConfig{PublicKey: "short"}},
		"reality bad short id":   {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "XHTTP", Security: pb.SecurityMode_REALITY, Reality: &pb.VlessRealityConfig{PublicKey: pub, ShortId: []string{"xyz"}}},
		"xhttp bad mode":         {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "XHTTP", XhttpMode: "fast"},
		"xhttp bad extra":        {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "XHTTP", XhttpExtra: "{"},
		"tls bad pin":            {Server: "a", Port: 1, Uuid: xhttpTestUUID, Transmission: "XHTTP", Security: pb.SecurityMode_TLS, TlsPinnedPeerCertSha256: "abc"},
	}
	for name, v := range bad {
		out := &pb.OutboundConfig{Tag: "out", Type: pb.OutboundType_VLESS, Settings: &pb.OutboundConfig_Vless{Vless: v}}
		if err := validateXrayConfig(nil, []*pb.OutboundConfig{out}); err == nil {
			t.Errorf("%s: expected validation error", name)
		} else if !strings.Contains(err.Error(), `vless outbound "out"`) {
			t.Errorf("%s: error does not name the outbound: %v", name, err)
		}
	}
	badInbound := &pb.InboundConfig{
		Name: "in", Protocol: &pb.InboundConfig_Vless{Vless: &pb.VlessConfig{Transmission: "XHTTP"}},
		Accounts: []*pb.Account{{Id: "user", Token: "this-is-not-a-uuid-and-is-too-long-for-v5"}},
	}
	if err := validateXrayConfig([]*pb.InboundConfig{badInbound}, nil); err == nil || !strings.Contains(err.Error(), `account "user"`) {
		t.Errorf("expected account token error, got %v", err)
	}
}
