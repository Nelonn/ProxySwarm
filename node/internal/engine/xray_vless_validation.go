package engine

// Explicit validation of VLESS settings for the Xray engine.
//
// Every rule here mirrors a check Xray itself performs (either while building
// the config, which takes the whole instance down, or per connection, which
// silently rejects every client). Validating up front turns both into a clear
// error that names the inbound/outbound and the offending field.
//
// Keep in sync with manager/src/pages/node_config/validation.rs.

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"proxyswarm/node/internal/logging"
	"proxyswarm/node/internal/pb"
	"strings"

	"github.com/xtls/xray-core/common/uuid"
	"github.com/xtls/xray-core/infra/conf"
	"github.com/xtls/xray-core/proxy/vless"
	xtls "github.com/xtls/xray-core/transport/internet/tls"
)

const (
	xrayFlowVision       = vless.XRV
	xrayFlowVisionUDP443 = vless.XRV + "-udp443"
)

// xrayVlessTransmissionNetwork maps a ProxySwarm VLESS transmission name to
// the Xray transport name. An empty transmission means RAW (tcp).
func xrayVlessTransmissionNetwork(transmission string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(transmission)) {
	case "", "TCP", "TCP (RAW)", "RAW":
		return "tcp", nil
	case "GRPC":
		return "grpc", nil
	case "WEBSOCKET", "WS":
		return "ws", nil
	case "MKCP", "KCP":
		return "kcp", nil
	case "HTTPUPGRADE":
		return "httpupgrade", nil
	case "SPLITHTTP", "XHTTP":
		return "xhttp", nil
	case "HTTP", "H2", "H3":
		return "", fmt.Errorf("transmission %q was removed from Xray; use XHTTP instead", transmission)
	case "QUIC":
		return "", fmt.Errorf("transmission %q was removed from Xray; use XHTTP instead", transmission)
	default:
		return "", fmt.Errorf("unsupported VLESS transmission %q for Xray", transmission)
	}
}

func validateXrayUUID(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("is empty")
	}
	if _, err := uuid.ParseString(value); err != nil {
		return fmt.Errorf("%q must be a UUID or a string of 1-30 bytes", value)
	}
	return nil
}

func validateXrayX25519Key(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("is empty")
	}
	key, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return fmt.Errorf("must be base64url without padding (as printed by `xray x25519`)")
	}
	if len(key) != 32 {
		return fmt.Errorf("must decode to 32 bytes, got %d", len(key))
	}
	return nil
}

func validateXrayRealityShortID(value string) error {
	value = strings.TrimSpace(value)
	if len(value) > 16 {
		return fmt.Errorf("short id %q is longer than 16 hex characters", value)
	}
	if len(value)%2 != 0 {
		return fmt.Errorf("short id %q must have an even number of hex characters", value)
	}
	if _, err := hex.DecodeString(value); err != nil {
		return fmt.Errorf("short id %q is not hex", value)
	}
	return nil
}

func validateXrayUTLSFingerprint(value string, allowUnsafe bool) error {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return nil
	}
	if value == "unsafe" || value == "hellogolang" {
		if allowUnsafe {
			return nil
		}
		return fmt.Errorf("fingerprint %q is not allowed here", value)
	}
	if xtls.GetFingerprint(value) == nil {
		return fmt.Errorf("unknown uTLS fingerprint %q", value)
	}
	return nil
}

func validateXrayPinnedPeerCertSha256(value string) error {
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		decoded, err := hex.DecodeString(strings.ReplaceAll(item, ":", ""))
		if err != nil || len(decoded) != 32 {
			return fmt.Errorf("pinned certificate hash %q must be 64 hex characters (SHA-256)", item)
		}
	}
	return nil
}

// validateXrayVlessFlow checks a flow value. For non-RAW transports the flow
// is ignored (see xrayVlessInboundFlow), so only RAW is checked strictly.
func validateXrayVlessFlow(flow string, network string, security pb.SecurityMode) error {
	flow = strings.TrimSpace(flow)
	switch flow {
	case "":
		return nil
	case xrayFlowVision, xrayFlowVisionUDP443:
	default:
		return fmt.Errorf("unsupported flow %q (allowed: %q, %q)", flow, xrayFlowVision, xrayFlowVisionUDP443)
	}
	if network != "tcp" {
		return nil
	}
	if security != pb.SecurityMode_TLS && security != pb.SecurityMode_REALITY {
		return fmt.Errorf("flow %q requires TLS or REALITY security", flow)
	}
	return nil
}

// buildXrayXHTTPSettings builds and fully validates XHTTP settings by running
// Xray's own config builder on them.
func buildXrayXHTTPSettings(path, host, mode, extra string) (*conf.SplitHTTPConfig, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("xhttp path %q must start with \"/\"", path)
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "":
		mode = "auto"
	case "auto", "packet-up", "stream-up", "stream-one":
	default:
		return nil, fmt.Errorf("unsupported xhttp mode %q (allowed: auto, packet-up, stream-up, stream-one)", mode)
	}
	cfg := &conf.SplitHTTPConfig{
		Path: path,
		Host: strings.TrimSpace(host),
		Mode: mode,
	}
	if extra = strings.TrimSpace(extra); extra != "" {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extra), &object); err != nil {
			return nil, fmt.Errorf("xhttp extra must be a JSON object: %v", err)
		}
		cfg.Extra = json.RawMessage(extra)
	}
	probe := *cfg
	if _, err := probe.Build(); err != nil {
		return nil, fmt.Errorf("invalid xhttp settings: %w", err)
	}
	return cfg, nil
}

// validateXrayVlessInbound validates a VLESS inbound handled by Xray.
func validateXrayVlessInbound(config *pb.InboundConfig) error {
	v := config.GetVless()
	if v == nil {
		return nil
	}
	wrap := func(field string, err error) error {
		return fmt.Errorf("vless inbound %q: %s: %w", config.Name, field, err)
	}
	network, err := xrayVlessTransmissionNetwork(v.Transmission)
	if err != nil {
		return wrap("transmission", err)
	}
	if err := validateXrayVlessFlow(v.Flow, network, v.Security); err != nil {
		return wrap("flow", err)
	}
	switch v.Security {
	case pb.SecurityMode_NONE, pb.SecurityMode_TLS:
	case pb.SecurityMode_REALITY:
		if network != "tcp" && network != "xhttp" && network != "grpc" {
			return wrap("security", fmt.Errorf("REALITY works only with RAW (TCP), XHTTP or gRPC transmission, not %q", v.Transmission))
		}
		r := v.Reality
		if r == nil {
			return wrap("reality", fmt.Errorf("settings are missing"))
		}
		if strings.TrimSpace(r.Dest) == "" {
			return wrap("reality.dest", fmt.Errorf("is empty"))
		}
		if err := validateXrayX25519Key(r.PrivateKey); err != nil {
			return wrap("reality.private_key", err)
		}
		serverNames := normalizedXrayServerNames(r.Sni)
		if len(serverNames) == 0 && v.Tls != nil {
			serverNames = normalizedXrayServerNames(v.Tls.ServerName)
		}
		if len(serverNames) == 0 {
			return wrap("reality.sni", fmt.Errorf("at least one server name is required"))
		}
		for _, shortID := range r.ShortId {
			if err := validateXrayRealityShortID(shortID); err != nil {
				return wrap("reality.short_id", err)
			}
		}
	default:
		return wrap("security", fmt.Errorf("unknown security mode %v", v.Security))
	}
	for _, account := range config.GetAccounts() {
		if strings.TrimSpace(account.GetId()) == "" {
			continue
		}
		if err := validateXrayUUID(account.Token); err != nil {
			return wrap(fmt.Sprintf("account %q token", account.GetId()), err)
		}
	}
	return nil
}

// validateXrayVlessOutbound validates a VLESS outbound handled by Xray.
func validateXrayVlessOutbound(tag string, v *pb.VlessOutboundConfig) error {
	wrap := func(field string, err error) error {
		return fmt.Errorf("vless outbound %q: %s: %w", tag, field, err)
	}
	if v == nil {
		return wrap("settings", fmt.Errorf("are missing"))
	}
	if strings.TrimSpace(v.Server) == "" {
		return wrap("server", fmt.Errorf("is empty"))
	}
	if v.Port <= 0 || v.Port > 65535 {
		return wrap("port", fmt.Errorf("%d is out of range 1-65535", v.Port))
	}
	if err := validateXrayUUID(v.Uuid); err != nil {
		return wrap("uuid", err)
	}
	network, err := xrayVlessTransmissionNetwork(v.Transmission)
	if err != nil {
		return wrap("transmission", err)
	}
	if err := validateXrayVlessFlow(v.Flow, network, v.Security); err != nil {
		return wrap("flow", err)
	}
	if network == "xhttp" {
		if _, err := buildXrayXHTTPSettings(v.XhttpPath, v.XhttpHost, v.XhttpMode, v.XhttpExtra); err != nil {
			return wrap("xhttp", err)
		}
	} else if strings.TrimSpace(v.XhttpPath+v.XhttpHost+v.XhttpMode+v.XhttpExtra) != "" {
		logging.Warnf("[xray] vless outbound %q: xhttp settings are ignored for transmission %q", tag, v.Transmission)
	}
	switch v.Security {
	case pb.SecurityMode_NONE:
	case pb.SecurityMode_TLS:
		if err := validateXrayPinnedPeerCertSha256(v.TlsPinnedPeerCertSha256); err != nil {
			return wrap("tls_pinned_peer_cert_sha256", err)
		}
		if err := validateXrayUTLSFingerprint(v.TlsFingerprint, true); err != nil {
			return wrap("tls_fingerprint", err)
		}
	case pb.SecurityMode_REALITY:
		if network != "tcp" && network != "xhttp" && network != "grpc" {
			return wrap("security", fmt.Errorf("REALITY works only with RAW (TCP), XHTTP or gRPC transmission, not %q", v.Transmission))
		}
		r := v.Reality
		if r == nil {
			return wrap("reality", fmt.Errorf("settings are missing"))
		}
		if err := validateXrayX25519Key(r.PublicKey); err != nil {
			return wrap("reality.public_key", err)
		}
		if err := validateXrayRealityShortID(firstRealityShortID(r.ShortId)); err != nil {
			return wrap("reality.short_id", err)
		}
		if err := validateXrayUTLSFingerprint(r.Utls, false); err != nil {
			return wrap("reality.utls", err)
		}
	default:
		return wrap("security", fmt.Errorf("unknown security mode %v", v.Security))
	}
	return nil
}

// validateXrayConfig validates everything the Xray engine is about to run.
// It is called before any change is applied, including account-only updates
// that do not restart Xray.
func validateXrayConfig(inbounds []*pb.InboundConfig, outbounds []*pb.OutboundConfig) error {
	for _, inbound := range inbounds {
		if inbound == nil {
			continue
		}
		if err := validateXrayVlessInbound(inbound); err != nil {
			return err
		}
	}
	for _, outbound := range outbounds {
		if outbound == nil || strings.TrimSpace(outbound.Tag) == "" || outbound.Type != pb.OutboundType_VLESS {
			continue
		}
		if err := validateXrayVlessOutbound(strings.TrimSpace(outbound.Tag), outbound.GetVless()); err != nil {
			return err
		}
	}
	return nil
}
