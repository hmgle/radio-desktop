use std::io::{self, BufRead, Write};
use std::path::Path;

use fxtranslate::engine::Engine;
use serde::{Deserialize, Serialize};

const PROTOCOL_VERSION: &str = "1";
const VOCAB_MODE: &str = "full";
const MAX_LINE_BYTES: usize = 4 * 1024 * 1024;
const MAX_BATCH_ITEMS: usize = 64;

#[derive(Debug, Deserialize)]
#[serde(tag = "op", rename_all = "snake_case")]
enum Request {
    Probe,
    Load {
        #[serde(rename = "packId")]
        pack_id: String,
        #[serde(rename = "modelPath")]
        model_path: String,
        #[serde(rename = "srcVocabPath")]
        src_vocab_path: String,
        #[serde(rename = "trgVocabPath")]
        trg_vocab_path: String,
    },
    Translate {
        #[serde(rename = "reqId")]
        req_id: String,
        items: Vec<TranslateItem>,
    },
    Unload,
    Shutdown,
}

#[derive(Debug, Deserialize, Serialize, PartialEq, Eq)]
struct TranslateItem {
    key: String,
    text: String,
}

#[derive(Debug, Serialize)]
struct Response {
    ok: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    version: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    backend: Option<&'static str>,
    #[serde(rename = "simdCompiled", skip_serializing_if = "Option::is_none")]
    simd_compiled: Option<bool>,
    #[serde(rename = "vocabMode", skip_serializing_if = "Option::is_none")]
    vocab_mode: Option<&'static str>,
    #[serde(rename = "packId", skip_serializing_if = "Option::is_none")]
    pack_id: Option<String>,
    #[serde(rename = "reqId", skip_serializing_if = "Option::is_none")]
    req_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    items: Option<Vec<TranslateItem>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<String>,
}

struct LoadedModel {
    pack_id: String,
    engine: Engine,
}

fn current_backend() -> &'static str {
    #[cfg(feature = "simd")]
    {
        fxtranslate::gemm::backend()
    }
    #[cfg(not(feature = "simd"))]
    {
        "scalar"
    }
}

fn is_simd_compiled() -> bool {
    current_backend() != "scalar"
}

fn probe_response(loaded_pack: Option<&str>) -> Response {
    Response {
        ok: true,
        version: Some(PROTOCOL_VERSION),
        backend: Some(current_backend()),
        simd_compiled: Some(is_simd_compiled()),
        vocab_mode: Some(VOCAB_MODE),
        pack_id: loaded_pack.map(str::to_string),
        req_id: None,
        items: None,
        error: None,
    }
}

fn error_response(req_id: Option<String>, msg: impl Into<String>) -> Response {
    Response {
        ok: false,
        version: None,
        backend: None,
        simd_compiled: None,
        vocab_mode: None,
        pack_id: None,
        req_id,
        items: None,
        error: Some(msg.into()),
    }
}

fn load_engine(
    model_path: &str,
    src_vocab_path: &str,
    trg_vocab_path: &str,
) -> Result<Engine, String> {
    let mp = Path::new(model_path);
    let sv = Path::new(src_vocab_path);
    let tv = Path::new(trg_vocab_path);
    // Prefer memory-mapped weights for lower settled RSS, falling back to owned load.
    // Intentionally omit lexical shortlist so full vocabulary decoding is always used.
    Engine::load_mmapped(mp, sv, tv).or_else(|_| Engine::load(mp, sv, tv))
}

fn translate_text(engine: &Engine, raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    engine.translate_long(trimmed)
}

fn handle_request(req: Request, state: &mut Option<LoadedModel>) -> (Response, bool) {
    match req {
        Request::Probe => (
            probe_response(state.as_ref().map(|m| m.pack_id.as_str())),
            false,
        ),
        Request::Load {
            pack_id,
            model_path,
            src_vocab_path,
            trg_vocab_path,
        } => {
            if pack_id.trim().is_empty() {
                return (error_response(None, "empty packId"), false);
            }
            if state.as_ref().is_some_and(|m| m.pack_id == pack_id) {
                return (
                    Response {
                        ok: true,
                        version: None,
                        backend: Some(current_backend()),
                        simd_compiled: Some(is_simd_compiled()),
                        vocab_mode: Some(VOCAB_MODE),
                        pack_id: Some(pack_id),
                        req_id: None,
                        items: None,
                        error: None,
                    },
                    false,
                );
            }
            // Drop the previous engine before mapping the new one to keep peak RSS bounded.
            *state = None;
            match load_engine(&model_path, &src_vocab_path, &trg_vocab_path) {
                Ok(engine) => {
                    *state = Some(LoadedModel {
                        pack_id: pack_id.clone(),
                        engine,
                    });
                    (
                        Response {
                            ok: true,
                            version: None,
                            backend: Some(current_backend()),
                            simd_compiled: Some(is_simd_compiled()),
                            vocab_mode: Some(VOCAB_MODE),
                            pack_id: Some(pack_id),
                            req_id: None,
                            items: None,
                            error: None,
                        },
                        false,
                    )
                }
                Err(err) => (error_response(None, format!("load failed: {err}")), false),
            }
        }
        Request::Translate { req_id, items } => {
            if items.len() > MAX_BATCH_ITEMS {
                return (
                    error_response(Some(req_id), "batch exceeds maximum item count"),
                    false,
                );
            }
            let Some(loaded) = state.as_ref() else {
                return (error_response(Some(req_id), "no model loaded"), false);
            };
            let mut out = Vec::with_capacity(items.len());
            for item in items {
                let translated = translate_text(&loaded.engine, &item.text);
                out.push(TranslateItem {
                    key: item.key,
                    text: translated,
                });
            }
            (
                Response {
                    ok: true,
                    version: None,
                    backend: None,
                    simd_compiled: None,
                    vocab_mode: None,
                    pack_id: Some(loaded.pack_id.clone()),
                    req_id: Some(req_id),
                    items: Some(out),
                    error: None,
                },
                false,
            )
        }
        Request::Unload => {
            *state = None;
            (
                Response {
                    ok: true,
                    version: None,
                    backend: None,
                    simd_compiled: None,
                    vocab_mode: None,
                    pack_id: None,
                    req_id: None,
                    items: None,
                    error: None,
                },
                false,
            )
        }
        Request::Shutdown => (
            Response {
                ok: true,
                version: None,
                backend: None,
                simd_compiled: None,
                vocab_mode: None,
                pack_id: None,
                req_id: None,
                items: None,
                error: None,
            },
            true,
        ),
    }
}

fn write_response(out: &mut impl Write, resp: &Response) -> io::Result<()> {
    serde_json::to_writer(&mut *out, resp)
        .map_err(|e| io::Error::new(io::ErrorKind::Other, e.to_string()))?;
    out.write_all(b"\n")?;
    out.flush()
}

fn read_bounded_line(reader: &mut impl BufRead, buf: &mut Vec<u8>) -> io::Result<Option<bool>> {
    buf.clear();
    let mut overflow = false;
    loop {
        let available = reader.fill_buf()?;
        if available.is_empty() {
            if buf.is_empty() && !overflow {
                return Ok(None);
            }
            return Ok(Some(overflow));
        }
        if let Some(pos) = available.iter().position(|&b| b == b'\n') {
            if !overflow {
                let take = pos;
                if buf.len() + take > MAX_LINE_BYTES {
                    overflow = true;
                } else {
                    buf.extend_from_slice(&available[..take]);
                }
            }
            reader.consume(pos + 1);
            return Ok(Some(overflow));
        }
        let len = available.len();
        if !overflow {
            if buf.len() + len > MAX_LINE_BYTES {
                overflow = true;
                buf.clear();
            } else {
                buf.extend_from_slice(available);
            }
        }
        reader.consume(len);
    }
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.iter().any(|a| a == "--probe") {
        let mut stdout = io::stdout().lock();
        if write_response(&mut stdout, &probe_response(None)).is_err() {
            std::process::exit(1);
        }
        return;
    }

    let stdin = io::stdin();
    let mut reader = io::BufReader::new(stdin.lock());
    let mut stdout = io::stdout().lock();
    let mut state: Option<LoadedModel> = None;
    let mut buf = Vec::with_capacity(4096);

    loop {
        match read_bounded_line(&mut reader, &mut buf) {
            Ok(None) => break,
            Ok(Some(true)) => {
                if write_response(&mut stdout, &error_response(None, "request line too large"))
                    .is_err()
                {
                    break;
                }
                continue;
            }
            Ok(Some(false)) => {}
            Err(_) => break,
        }

        let trimmed = match std::str::from_utf8(&buf) {
            Ok(s) => s.trim(),
            Err(_) => {
                if write_response(&mut stdout, &error_response(None, "invalid UTF-8 request"))
                    .is_err()
                {
                    break;
                }
                continue;
            }
        };
        if trimmed.is_empty() {
            continue;
        }

        let (resp, should_exit) = match serde_json::from_str::<Request>(trimmed) {
            Ok(req) => handle_request(req, &mut state),
            Err(err) => (error_response(None, format!("invalid request: {err}")), false),
        };
        if write_response(&mut stdout, &resp).is_err() {
            break;
        }
        if should_exit {
            break;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn probe_reports_full_vocab_and_protocol() {
        let resp = probe_response(None);
        assert!(resp.ok);
        assert_eq!(resp.version, Some(PROTOCOL_VERSION));
        assert_eq!(resp.vocab_mode, Some("full"));
        assert!(resp.backend.is_some());
    }

    #[test]
    fn translate_without_loaded_model_returns_error() {
        let mut state = None;
        let (resp, exit) = handle_request(
            Request::Translate {
                req_id: "r1".into(),
                items: vec![TranslateItem {
                    key: "k1".into(),
                    text: "hello".into(),
                }],
            },
            &mut state,
        );
        assert!(!resp.ok);
        assert!(!exit);
        assert_eq!(resp.req_id.as_deref(), Some("r1"));
        assert!(resp.error.unwrap_or_default().contains("no model loaded"));
    }

    #[test]
    fn shutdown_sets_exit_flag() {
        let mut state = None;
        let (resp, exit) = handle_request(Request::Shutdown, &mut state);
        assert!(resp.ok);
        assert!(exit);
    }

    #[test]
    fn read_bounded_line_rejects_oversized_line_without_desync() {
        let mut raw = vec![b'a'; MAX_LINE_BYTES + 16];
        raw.push(b'\n');
        raw.extend_from_slice(b"{\"op\":\"probe\"}\n");
        let mut cur = io::Cursor::new(raw);
        let mut buf = Vec::new();
        assert_eq!(read_bounded_line(&mut cur, &mut buf).unwrap(), Some(true));
        assert_eq!(read_bounded_line(&mut cur, &mut buf).unwrap(), Some(false));
        assert_eq!(std::str::from_utf8(&buf).unwrap(), "{\"op\":\"probe\"}");
        assert_eq!(read_bounded_line(&mut cur, &mut buf).unwrap(), None);
    }
}
