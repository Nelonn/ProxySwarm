package engine

import (
	"encoding/json"
	"os"
	"proxyswarm/node/internal/pb"
	"testing"
)

// Shared with manager/src/pages/node_config/validation.rs: both validators
// must agree with the expectations in this file.
const vlessValidationFixture = "../../../testdata/vless_outbound_validation_cases.json"

type vlessValidationFixtureCase struct {
	Name         string `json:"name"`
	NodeValid    bool   `json:"node_valid"`
	ManagerValid bool   `json:"manager_valid"`
	Outbound     struct {
		Server           string `json:"server"`
		Port             int32  `json:"port"`
		UUID             string `json:"uuid"`
		Transmission     string `json:"transmission"`
		Security         string `json:"security"`
		Flow             string `json:"flow"`
		XHTTPPath        string `json:"xhttp_path"`
		XHTTPMode        string `json:"xhttp_mode"`
		XHTTPExtra       string `json:"xhttp_extra"`
		TLSPin           string `json:"tls_pin"`
		TLSFingerprint   string `json:"tls_fingerprint"`
		RealityPublicKey string `json:"reality_public_key"`
		RealityShortID   string `json:"reality_short_id"`
		RealityUTLS      string `json:"reality_utls"`
	} `json:"outbound"`
}

func TestVlessValidationSharedFixture(t *testing.T) {
	raw, err := os.ReadFile(vlessValidationFixture)
	if err != nil {
		t.Fatal(err)
	}
	var cases []vlessValidationFixtureCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if tc.ManagerValid && !tc.NodeValid {
			t.Errorf("%s: fixture is inconsistent: the manager must never accept what the node rejects", tc.Name)
		}
		o := tc.Outbound
		v := &pb.VlessOutboundConfig{
			Server: o.Server, Port: o.Port, Uuid: o.UUID, Transmission: o.Transmission,
			Security: pb.SecurityMode(pb.SecurityMode_value[o.Security]), Flow: o.Flow,
			XhttpPath: o.XHTTPPath, XhttpMode: o.XHTTPMode, XhttpExtra: o.XHTTPExtra,
			TlsPinnedPeerCertSha256: o.TLSPin, TlsFingerprint: o.TLSFingerprint,
			Tls:     &pb.TLSConfig{ServerName: "example.com"},
			Reality: &pb.VlessRealityConfig{PublicKey: o.RealityPublicKey, ShortId: []string{o.RealityShortID}, Sni: "example.com", Utls: o.RealityUTLS},
		}
		outbound := &pb.OutboundConfig{Tag: "out", Type: pb.OutboundType_VLESS, Settings: &pb.OutboundConfig_Vless{Vless: v}}
		err := validateXrayConfig(nil, []*pb.OutboundConfig{outbound})
		if (err == nil) != tc.NodeValid {
			t.Errorf("%s: node_valid=%v, validation error=%v", tc.Name, tc.NodeValid, err)
			continue
		}
		if err == nil {
			socks := &pb.InboundConfig{Name: "socks", Listen: "127.0.0.1", Port: 20002, Protocol: &pb.InboundConfig_Socks5{Socks5: &pb.Socks5InboundConfig{}}}
			if err := matrixInstantiate(t, []*pb.InboundConfig{socks}, []*pb.OutboundConfig{outbound}, nil); err != nil {
				t.Errorf("%s: accepted by validation but xray failed: %v", tc.Name, err)
			}
		}
	}
}
