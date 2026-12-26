//! Explicit validation of the config that is about to be deployed to a node.
//!
//! The rules mirror what Xray / sing-box enforce, so a config that passes here
//! does not take an engine down or silently reject every client on the node.
//! Keep in sync with node/internal/engine/xray_vless_validation.go and
//! validateSingBoxConfig in node/internal/engine/singbox.go.

use crate::pb::proxyswarm::{
    inbound_config::Protocol, outbound_config::Settings, CoreType, FullConfig, InboundConfig,
    OutboundType, SecurityMode, VlessConfig, VlessOutboundConfig,
};
use base64::Engine as _;

const FLOW_VISION: &str = "xtls-rprx-vision";
const FLOW_VISION_UDP443: &str = "xtls-rprx-vision-udp443";

/// uTLS fingerprint names Xray accepts (transport/internet/tls/tls.go).
const XRAY_FINGERPRINTS: &[&str] = &[
    "chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random",
    "randomized", "randomizednoalpn", "hellofirefox_99", "hellofirefox_102", "hellofirefox_105",
    "hellofirefox_120", "hellochrome_83", "hellochrome_87", "hellochrome_96", "hellochrome_100",
    "hellochrome_102", "hellochrome_106_shuffle", "hellochrome_120", "hellochrome_131",
    "helloios_13", "helloios_14", "helloedge_85", "helloedge_106", "hellosafari_16_0",
    "hello360_11_0", "helloqq_11_1", "hellorandomized", "hellorandomizedalpn",
    "hellorandomizednoalpn", "hellofirefox_auto", "hellofirefox_55", "hellofirefox_56",
    "hellofirefox_63", "hellofirefox_65", "hellochrome_auto", "hellochrome_58", "hellochrome_62",
    "hellochrome_70", "hellochrome_72", "helloios_auto", "helloios_11_1", "helloios_12_1",
    "helloandroid_11_okhttp", "helloedge_auto", "hellosafari_auto", "hello360_auto",
    "hello360_7_5", "helloqq_auto", "hellochrome_100_psk", "hellochrome_112_psk_shuf",
    "hellochrome_114_padding_psk_shuf", "hellochrome_115_pq", "hellochrome_115_pq_psk",
    "hellochrome_120_pq",
];

#[derive(Clone, Copy, PartialEq, Eq)]
enum Engine {
    Xray,
    SingBox,
    Other,
}

fn inbound_engine(inbound: &InboundConfig) -> Engine {
    match &inbound.protocol {
        Some(Protocol::Trusttunnel(_)) => Engine::Other,
        Some(Protocol::VlessReverseProxy(_))
        | Some(Protocol::Tproxy(_))
        | Some(Protocol::Wireguard(_)) => Engine::Xray,
        _ if inbound.core == CoreType::Xray as i32 => Engine::Xray,
        _ => Engine::SingBox,
    }
}

/// Maps a VLESS transmission to Xray's transport name.
fn xray_network(transmission: &str) -> Result<&'static str, String> {
    match transmission.trim().to_uppercase().as_str() {
        "" | "TCP" | "TCP (RAW)" | "RAW" => Ok("tcp"),
        "GRPC" => Ok("grpc"),
        "WEBSOCKET" | "WS" => Ok("ws"),
        "MKCP" | "KCP" => Ok("kcp"),
        "HTTPUPGRADE" => Ok("httpupgrade"),
        "SPLITHTTP" | "XHTTP" => Ok("xhttp"),
        "HTTP" | "H2" | "H3" | "QUIC" => Err(format!(
            "transmission \"{}\" was removed from Xray; use XHTTP instead",
            transmission
        )),
        _ => Err(format!(
            "unsupported VLESS transmission \"{}\" for Xray",
            transmission
        )),
    }
}

fn singbox_transmission(transmission: &str) -> Result<(), String> {
    match transmission.trim() {
        "" | "TCP" | "HTTP" | "gRPC" | "WebSocket" | "HttpUpgrade" => Ok(()),
        "mKCP" | "SplitHTTP" | "XHTTP" => Err(format!(
            "transmission \"{}\" requires the Xray core",
            transmission
        )),
        _ => Err(format!(
            "unsupported VLESS transmission \"{}\" for sing-box",
            transmission
        )),
    }
}

/// Xray accepts a UUID or any string of 1-30 bytes (mapped to UUIDv5).
fn check_uuid(value: &str) -> Result<(), String> {
    let value = value.trim();
    let len = value.len();
    if len == 0 {
        return Err("is empty".to_string());
    }
    if len <= 30 {
        return Ok(());
    }
    let hex: String = value.chars().filter(|c| *c != '-').collect();
    if (32..=36).contains(&len) && hex.len() == 32 && hex.chars().all(|c| c.is_ascii_hexdigit()) {
        return Ok(());
    }
    Err(format!(
        "\"{}\" must be a UUID or a string of 1-30 bytes",
        value
    ))
}

fn check_x25519_key(value: &str) -> Result<(), String> {
    let value = value.trim();
    if value.is_empty() {
        return Err("is empty".to_string());
    }
    match base64::engine::general_purpose::URL_SAFE_NO_PAD.decode(value) {
        Ok(bytes) if bytes.len() == 32 => Ok(()),
        Ok(bytes) => Err(format!("must decode to 32 bytes, got {}", bytes.len())),
        Err(_) => Err("must be base64url without padding (as printed by `xray x25519`)".to_string()),
    }
}

fn check_short_id(value: &str) -> Result<(), String> {
    let value = value.trim();
    if value.len() > 16 {
        return Err(format!("short id \"{}\" is longer than 16 hex characters", value));
    }
    if value.len() % 2 != 0 {
        return Err(format!(
            "short id \"{}\" must have an even number of hex characters",
            value
        ));
    }
    if !value.chars().all(|c| c.is_ascii_hexdigit()) {
        return Err(format!("short id \"{}\" is not hex", value));
    }
    Ok(())
}

fn check_fingerprint(value: &str, allow_unsafe: bool) -> Result<(), String> {
    let value = value.trim().to_lowercase();
    if value.is_empty() {
        return Ok(());
    }
    if value == "unsafe" || value == "hellogolang" {
        return if allow_unsafe {
            Ok(())
        } else {
            Err(format!("fingerprint \"{}\" is not allowed here", value))
        };
    }
    if XRAY_FINGERPRINTS.contains(&value.as_str()) {
        Ok(())
    } else {
        Err(format!("unknown uTLS fingerprint \"{}\"", value))
    }
}

fn check_pinned_sha256(value: &str) -> Result<(), String> {
    for item in value.split(',').map(str::trim).filter(|item| !item.is_empty()) {
        let hex = item.replace(':', "");
        if hex.len() != 64 || !hex.chars().all(|c| c.is_ascii_hexdigit()) {
            return Err(format!(
                "pinned certificate hash \"{}\" must be 64 hex characters (SHA-256)",
                item
            ));
        }
    }
    Ok(())
}

fn check_flow(flow: &str, network: &str, security: i32) -> Result<(), String> {
    let flow = flow.trim();
    if flow.is_empty() {
        return Ok(());
    }
    if flow != FLOW_VISION && flow != FLOW_VISION_UDP443 {
        return Err(format!(
            "unsupported flow \"{}\" (allowed: {}, {})",
            flow, FLOW_VISION, FLOW_VISION_UDP443
        ));
    }
    if network != "tcp" {
        return Err(format!(
            "flow \"{}\" works only with TCP (RAW) transmission; set Flow to None",
            flow
        ));
    }
    if security != SecurityMode::Tls as i32 && security != SecurityMode::Reality as i32 {
        return Err(format!("flow \"{}\" requires TLS or Reality security", flow));
    }
    Ok(())
}

/// Parses Xray's Int32Range: a number or a "from-to" string.
fn parse_range(value: &serde_json::Value) -> Option<(i64, i64)> {
    match value {
        serde_json::Value::Number(number) => number.as_i64().map(|n| (n, n)),
        serde_json::Value::String(text) => {
            let text = text.trim();
            if text.is_empty() {
                return Some((0, 0));
            }
            let (left, right) = match text.find('-').filter(|index| *index > 0) {
                Some(index) => (&text[..index], &text[index + 1..]),
                None => (text, text),
            };
            let left = left.trim().parse::<i64>().ok()?;
            let right = right.trim().parse::<i64>().ok()?;
            Some((left.min(right), left.max(right)))
        }
        _ => None,
    }
}

/// Mirrors SplitHTTPConfig.Build() in Xray's infra/conf.
fn check_xhttp(path: &str, mode: &str, extra: &str) -> Result<(), String> {
    let path = path.trim();
    if !path.is_empty() && !path.starts_with('/') {
        return Err(format!("xhttp path \"{}\" must start with \"/\"", path));
    }
    let mode = match mode.trim().to_lowercase().as_str() {
        "" => "auto".to_string(),
        value @ ("auto" | "packet-up" | "stream-up" | "stream-one") => value.to_string(),
        value => {
            return Err(format!(
                "unsupported xhttp mode \"{}\" (allowed: auto, packet-up, stream-up, stream-one)",
                value
            ))
        }
    };
    let extra = extra.trim();
    if extra.is_empty() {
        return Ok(());
    }
    let object = match serde_json::from_str::<serde_json::Value>(extra) {
        Ok(serde_json::Value::Object(object)) => object,
        Ok(_) => return Err("xhttp extra must be a JSON object".to_string()),
        Err(error) => return Err(format!("xhttp extra must be a JSON object: {}", error)),
    };
    let ranges = [
        "xPaddingBytes",
        "scMaxEachPostBytes",
        "scMinPostsIntervalMs",
        "scStreamUpServerSecs",
        "uplinkChunkSize",
    ];
    for key in ranges {
        if let Some(value) = object.get(key) {
            if parse_range(value).is_none() {
                return Err(format!("xhttp extra: \"{}\" must be a number or \"from-to\"", key));
            }
        }
    }
    if let Some((from, to)) = object.get("xPaddingBytes").and_then(parse_range) {
        if (from, to) != (0, 0) && (from <= 0 || to <= 0) {
            return Err("xhttp extra: xPaddingBytes cannot be disabled".to_string());
        }
    }
    if let Some(serde_json::Value::Object(headers)) = object.get("headers") {
        if headers.keys().any(|key| key.eq_ignore_ascii_case("host")) {
            return Err("xhttp extra: \"headers\" can't contain \"host\"".to_string());
        }
    }
    let text = |key: &str| {
        object
            .get(key)
            .and_then(|value| value.as_str())
            .unwrap_or("")
            .to_string()
    };
    let check_enum = |key: &str, allowed: &[&str]| -> Result<(), String> {
        let value = text(key);
        if value.is_empty() || allowed.contains(&value.as_str()) {
            Ok(())
        } else {
            Err(format!(
                "xhttp extra: unsupported {} \"{}\" (allowed: {})",
                key,
                value,
                allowed.join(", ")
            ))
        }
    };
    check_enum("xPaddingPlacement", &["cookie", "header", "query", "queryInHeader"])?;
    check_enum("xPaddingMethod", &["repeat-x", "tokenish"])?;
    check_enum("sessionPlacement", &["path", "cookie", "header", "query"])?;
    check_enum("seqPlacement", &["path", "cookie", "header", "query"])?;
    check_enum("uplinkDataPlacement", &["auto", "body", "cookie", "header"])?;
    let uplink_data = text("uplinkDataPlacement");
    if (uplink_data == "cookie" || uplink_data == "header") && mode != "packet-up" {
        return Err(format!(
            "xhttp extra: uplinkDataPlacement \"{}\" requires packet-up mode",
            uplink_data
        ));
    }
    if text("uplinkHTTPMethod").eq_ignore_ascii_case("GET") && mode != "packet-up" {
        return Err("xhttp extra: uplinkHTTPMethod GET requires packet-up mode".to_string());
    }
    if let Some(serde_json::Value::Object(xmux)) = object.get("xmux") {
        for key in [
            "maxConcurrency",
            "maxConnections",
            "cMaxReuseTimes",
            "hMaxRequestTimes",
            "hMaxReusableSecs",
        ] {
            if let Some(value) = xmux.get(key) {
                if parse_range(value).is_none() {
                    return Err(format!(
                        "xhttp extra: xmux.{} must be a number or \"from-to\"",
                        key
                    ));
                }
            }
        }
        let upper = |key: &str| xmux.get(key).and_then(parse_range).map(|(_, to)| to).unwrap_or(0);
        if upper("maxConnections") > 0 && upper("maxConcurrency") > 0 {
            return Err(
                "xhttp extra: xmux.maxConnections cannot be set together with maxConcurrency"
                    .to_string(),
            );
        }
    }
    Ok(())
}

fn check_reality_transport(network: &str, transmission: &str) -> Result<(), String> {
    if matches!(network, "tcp" | "xhttp" | "grpc") {
        Ok(())
    } else {
        Err(format!(
            "Reality works only with TCP (RAW), XHTTP or gRPC transmission, not \"{}\"",
            transmission
        ))
    }
}

fn validate_xray_vless_inbound(inbound: &InboundConfig, vless: &VlessConfig) -> Vec<String> {
    let mut errors = Vec::new();
    let mut push = |field: &str, error: String| {
        errors.push(format!(
            "VLESS inbound \"{}\": {}: {}",
            inbound.name, field, error
        ))
    };
    let network = match xray_network(&vless.transmission) {
        Ok(network) => network,
        Err(error) => {
            push("transmission", error);
            return errors;
        }
    };
    if let Err(error) = check_flow(&vless.flow, network, vless.security) {
        push("flow", error);
    }
    if vless.security == SecurityMode::Tls as i32 {
        let tls = vless.tls.as_ref();
        if !tls.map(|tls| tls.enabled).unwrap_or(false)
            || tls
                .map(|tls| tls.certificate_name.trim().is_empty())
                .unwrap_or(true)
        {
            push("tls", "a certificate is required".to_string());
        }
    } else if vless.security == SecurityMode::Reality as i32 {
        if let Err(error) = check_reality_transport(network, &vless.transmission) {
            push("security", error);
        }
        match vless.reality.as_ref() {
            None => push("reality", "settings are missing".to_string()),
            Some(reality) => {
                if reality.dest.trim().is_empty() {
                    push("reality dest", "is empty".to_string());
                }
                if let Err(error) = check_x25519_key(&reality.private_key) {
                    push("reality private key", error);
                }
                let tls_name = vless
                    .tls
                    .as_ref()
                    .map(|tls| tls.server_name.trim().to_string())
                    .unwrap_or_default();
                if reality.sni.trim().is_empty() && tls_name.is_empty() {
                    push("reality SNI", "at least one server name is required".to_string());
                }
                for short_id in &reality.short_id {
                    if let Err(error) = check_short_id(short_id) {
                        push("reality short id", error);
                    }
                }
            }
        }
    }
    for account in &inbound.accounts {
        if account.id.trim().is_empty() {
            continue;
        }
        if let Err(error) = check_uuid(&account.token) {
            push(&format!("account \"{}\" token", account.name), error);
        }
    }
    errors
}

fn validate_xray_vless_outbound(tag: &str, vless: &VlessOutboundConfig) -> Vec<String> {
    let mut errors = Vec::new();
    let mut push =
        |field: &str, error: String| errors.push(format!("VLESS outbound \"{}\": {}: {}", tag, field, error));
    if vless.server.trim().is_empty() {
        push("server", "is empty".to_string());
    }
    if vless.port <= 0 || vless.port > 65535 {
        push("port", format!("{} is out of range 1-65535", vless.port));
    }
    if let Err(error) = check_uuid(&vless.uuid) {
        push("UUID", error);
    }
    let network = match xray_network(&vless.transmission) {
        Ok(network) => network,
        Err(error) => {
            push("transmission", error);
            return errors;
        }
    };
    if let Err(error) = check_flow(&vless.flow, network, vless.security) {
        push("flow", error);
    }
    if network == "xhttp" {
        if let Err(error) = check_xhttp(&vless.xhttp_path, &vless.xhttp_mode, &vless.xhttp_extra) {
            push("XHTTP", error);
        }
    }
    if vless.security == SecurityMode::Tls as i32 {
        if let Err(error) = check_pinned_sha256(&vless.tls_pinned_peer_cert_sha256) {
            push("pinned certificate", error);
        }
        if let Err(error) = check_fingerprint(&vless.tls_fingerprint, true) {
            push("TLS fingerprint", error);
        }
    } else if vless.security == SecurityMode::Reality as i32 {
        if let Err(error) = check_reality_transport(network, &vless.transmission) {
            push("security", error);
        }
        match vless.reality.as_ref() {
            None => push("reality", "settings are missing".to_string()),
            Some(reality) => {
                if let Err(error) = check_x25519_key(&reality.public_key) {
                    push("reality public key", error);
                }
                let first = reality
                    .short_id
                    .iter()
                    .map(|id| id.trim())
                    .find(|id| !id.is_empty())
                    .unwrap_or("");
                if let Err(error) = check_short_id(first) {
                    push("reality short id", error);
                }
                if let Err(error) = check_fingerprint(&reality.utls, false) {
                    push("reality uTLS", error);
                }
            }
        }
    }
    errors
}

/// Validates a config before it is deployed. Returns every problem found;
/// an empty list means the config is safe to send to the node.
pub(super) fn validate_full_config(config: &FullConfig) -> Vec<String> {
    let mut errors = Vec::new();
    let enabled: Vec<&InboundConfig> = config.inbounds.iter().filter(|i| i.enabled).collect();
    let has_xray = enabled.iter().any(|i| inbound_engine(i) == Engine::Xray);
    let has_singbox = enabled.iter().any(|i| inbound_engine(i) == Engine::SingBox);

    for inbound in &enabled {
        if let Some(Protocol::Vless(vless)) = &inbound.protocol {
            match inbound_engine(inbound) {
                Engine::Xray => errors.extend(validate_xray_vless_inbound(inbound, vless)),
                Engine::SingBox => {
                    if let Err(error) = singbox_transmission(&vless.transmission) {
                        errors.push(format!("VLESS inbound \"{}\": {}", inbound.name, error));
                    }
                }
                Engine::Other => {}
            }
        }
    }

    for outbound in &config.outbounds {
        if outbound.r#type != OutboundType::Vless as i32 {
            continue;
        }
        let Some(Settings::Vless(vless)) = &outbound.settings else {
            continue;
        };
        if has_xray {
            errors.extend(validate_xray_vless_outbound(&outbound.tag, vless));
        }
        if has_singbox {
            if let Err(error) = singbox_transmission(&vless.transmission) {
                errors.push(format!(
                    "VLESS outbound \"{}\": {} (this node also runs a sing-box inbound)",
                    outbound.tag, error
                ));
            }
        }
    }
    errors
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn uuid_rules_match_xray() {
        assert!(check_uuid("b831381d-6324-4d53-ad4f-8cda48b30811").is_ok());
        assert!(check_uuid("b831381d63244d53ad4f8cda48b30811").is_ok());
        assert!(check_uuid("short-id").is_ok());
        assert!(check_uuid("").is_err());
        assert!(check_uuid("this-is-not-a-uuid-and-is-too-long-for-v5").is_err());
    }

    #[test]
    fn flow_rules() {
        let tls = SecurityMode::Tls as i32;
        assert!(check_flow("", "xhttp", tls).is_ok());
        assert!(check_flow(FLOW_VISION, "tcp", tls).is_ok());
        assert!(check_flow(FLOW_VISION, "xhttp", tls).is_err());
        assert!(check_flow(FLOW_VISION, "tcp", SecurityMode::None as i32).is_err());
        assert!(check_flow("xtls-rprx-direct", "tcp", tls).is_err());
    }

    #[test]
    fn transmission_rules() {
        assert_eq!(xray_network("XHTTP"), Ok("xhttp"));
        assert_eq!(xray_network("SplitHTTP"), Ok("xhttp"));
        assert!(xray_network("HTTP").is_err());
        assert!(xray_network("bogus").is_err());
        assert!(singbox_transmission("XHTTP").is_err());
        assert!(singbox_transmission("HTTP").is_ok());
    }

    #[test]
    fn xhttp_rules_match_xray() {
        let link_extra = r#"{"scMaxEachPostBytes":"1000000","scMinPostsIntervalMs":"30","xPaddingBytes":"100-1000","xmux":{"cMaxReuseTimes":"0","hMaxRequestTimes":"600-900","hMaxReusableSecs":"1800-3000","maxConcurrency":"16-32","maxConnections":"0"}}"#;
        assert!(check_xhttp("", "", "").is_ok());
        assert!(check_xhttp("/", "auto", link_extra).is_ok());
        assert!(check_xhttp("no-slash", "", "").is_err());
        assert!(check_xhttp("", "fast", "").is_err());
        assert!(check_xhttp("", "", "not json").is_err());
        assert!(check_xhttp("", "", "[1]").is_err());
        assert!(check_xhttp("", "", r#"{"xPaddingBytes":"0-5"}"#).is_err());
        assert!(check_xhttp("", "", r#"{"headers":{"Host":"x"}}"#).is_err());
        assert!(check_xhttp("", "stream-up", r#"{"uplinkHTTPMethod":"GET"}"#).is_err());
        assert!(check_xhttp("", "packet-up", r#"{"uplinkHTTPMethod":"GET"}"#).is_ok());
        assert!(check_xhttp("", "", r#"{"xmux":{"maxConnections":2,"maxConcurrency":"2"}}"#).is_err());
    }

    #[test]
    fn key_and_pin_rules() {
        assert!(check_x25519_key("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA").is_ok());
        assert!(check_x25519_key("short").is_err());
        assert!(check_short_id("abcd").is_ok());
        assert!(check_short_id("").is_ok());
        assert!(check_short_id("abc").is_err());
        assert!(check_short_id("zz").is_err());
        assert!(check_pinned_sha256(&"ab".repeat(32)).is_ok());
        assert!(check_pinned_sha256("abc").is_err());
        assert!(check_fingerprint("unsafe", true).is_ok());
        assert!(check_fingerprint("unsafe", false).is_err());
        assert!(check_fingerprint("nosuchbrowser", true).is_err());
    }
}

#[cfg(test)]
mod fixture_tests {
    use super::*;
    use crate::pb::proxyswarm::{OutboundConfig, TlsConfig, VlessRealityConfig};

    // Shared with node/internal/engine/xray_validation_fixture_test.go.
    const FIXTURE: &str =
        include_str!("../../../../testdata/vless_outbound_validation_cases.json");

    fn field(value: &serde_json::Value, key: &str) -> String {
        value[key].as_str().unwrap_or_default().to_string()
    }

    #[test]
    fn shared_fixture() {
        let cases: Vec<serde_json::Value> = serde_json::from_str(FIXTURE).unwrap();
        assert!(!cases.is_empty());
        let mut failures = Vec::new();
        for case in &cases {
            let name = case["name"].as_str().unwrap();
            let expected = case["manager_valid"].as_bool().unwrap();
            let o = &case["outbound"];
            let security = match field(o, "security").as_str() {
                "TLS" => SecurityMode::Tls,
                "REALITY" => SecurityMode::Reality,
                _ => SecurityMode::None,
            } as i32;
            let vless = VlessOutboundConfig {
                server: field(o, "server"),
                port: o["port"].as_i64().unwrap() as i32,
                uuid: field(o, "uuid"),
                flow: field(o, "flow"),
                security,
                transmission: field(o, "transmission"),
                tls: Some(TlsConfig {
                    enabled: security == SecurityMode::Tls as i32,
                    server_name: "example.com".to_string(),
                    certificate_name: String::new(),
                }),
                reality: Some(VlessRealityConfig {
                    public_key: field(o, "reality_public_key"),
                    short_id: vec![field(o, "reality_short_id")],
                    sni: "example.com".to_string(),
                    utls: field(o, "reality_utls"),
                    ..Default::default()
                }),
                xhttp_path: field(o, "xhttp_path"),
                xhttp_host: String::new(),
                xhttp_mode: field(o, "xhttp_mode"),
                xhttp_extra: field(o, "xhttp_extra"),
                tls_pinned_peer_cert_sha256: field(o, "tls_pin"),
                tls_fingerprint: field(o, "tls_fingerprint"),
            };
            let errors = validate_xray_vless_outbound("out", &vless);
            if errors.is_empty() != expected {
                failures.push(format!("{}: manager_valid={} errors={:?}", name, expected, errors));
            }
        }
        assert!(failures.is_empty(), "{:#?}", failures);
    }

    #[test]
    fn deploy_config_is_blocked_for_vision_on_xhttp_inbound() {
        let inbound = InboundConfig {
            name: "in".to_string(),
            enabled: true,
            core: CoreType::Xray as i32,
            protocol: Some(Protocol::Vless(VlessConfig {
                flow: FLOW_VISION.to_string(),
                security: SecurityMode::None as i32,
                transmission: "XHTTP".to_string(),
                ..Default::default()
            })),
            ..Default::default()
        };
        let config = FullConfig {
            inbounds: vec![inbound],
            outbounds: vec![OutboundConfig::default()],
            ..Default::default()
        };
        let errors = validate_full_config(&config);
        assert_eq!(errors.len(), 1, "{:?}", errors);
        assert!(errors[0].contains("TCP (RAW)"));
    }
}
