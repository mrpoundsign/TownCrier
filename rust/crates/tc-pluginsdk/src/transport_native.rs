//! Native subprocess loopback TCP IPC transport (`TCRP` preamble + framed Protobuf).

use std::collections::HashMap;
use std::env;
use std::io::{ErrorKind, Read, Write};
use std::net::TcpStream;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{mpsc, Arc};
use std::thread;

use parking_lot::Mutex;
use tc_proto::plugin::v1 as pb;

use crate::errors::{from_proto, ApiError, SdkError};
use crate::framing::{
    read_frame, write_frame, write_preamble, FramingError, ABI_MAJOR, ABI_MINOR, ENV_IPC_ADDR,
    ENV_IPC_TOKEN,
};
use crate::host::{Host, HostTransport};
use crate::plugin::{dispatch_envelope, Plugin};

/// Connects to TownCrier over authenticated loopback TCP using `TOWNCRIER_IPC_ADDR`
/// and `TOWNCRIER_IPC_TOKEN`, performs the `TCRP` handshake, and serves `plugin` until
/// `Shutdown` or EOF.
pub fn run(plugin: Arc<dyn Plugin>) -> Result<(), SdkError> {
    let addr = env::var(ENV_IPC_ADDR).unwrap_or_default();
    let token = env::var(ENV_IPC_TOKEN).unwrap_or_default();
    let addr = addr.trim();
    let token = token.trim();
    if addr.is_empty() || token.is_empty() {
        return Err(SdkError::Message(format!(
            "pluginsdk: missing {ENV_IPC_ADDR} or {ENV_IPC_TOKEN} environment variable"
        )));
    }

    let mut stream = TcpStream::connect(addr)?;
    let (mut major, mut min_minor) = (ABI_MAJOR as u16, ABI_MINOR as u16);
    if let Some(m) = plugin.manifest() {
        if let Some(ver) = m.api_version {
            if ver.major > 0 {
                major = ver.major as u16;
            }
            min_minor = ver.min_host_minor as u16;
        }
    }

    write_preamble(&mut stream, major, min_minor, token)?;
    let hs: pb::HandshakeResponse = read_frame(&mut stream)?;
    if !hs.ok {
        if let Some(api_err) = from_proto(hs.error.as_ref()) {
            return Err(SdkError::Api(api_err));
        }
        return Err(SdkError::Message(
            "pluginsdk: host rejected handshake".into(),
        ));
    }

    Ok(serve_tcp(stream, plugin)?)
}

/// Serves a `Plugin` over an already-authenticated `TcpStream`.
pub fn serve_tcp(stream: TcpStream, plugin: Arc<dyn Plugin>) -> Result<(), FramingError> {
    let reader = stream.try_clone()?;
    serve_conn(reader, stream, plugin)
}

/// Serves a `Plugin` over an already-authenticated split read/write stream until `Shutdown` or EOF.
pub fn serve_conn<R, W>(
    mut reader: R,
    writer: W,
    plugin: Arc<dyn Plugin>,
) -> Result<(), FramingError>
where
    R: Read,
    W: Write + Send + 'static,
{
    let tr = Arc::new(NativeTransport {
        writer: Mutex::new(writer),
        next_id: AtomicU64::new(0),
        pending: Mutex::new(PendingState {
            closed: false,
            map: HashMap::new(),
        }),
    });
    let host = Arc::new(Host::new(tr.clone()));

    let mut handles = Vec::new();
    let mut read_err = None;

    loop {
        let env: pb::HostEnvelope = match read_frame(&mut reader) {
            Ok(e) => e,
            Err(FramingError::Io(ref io_err))
                if matches!(
                    io_err.kind(),
                    ErrorKind::UnexpectedEof | ErrorKind::ConnectionReset | ErrorKind::BrokenPipe
                ) =>
            {
                break;
            }
            Err(err) => {
                read_err = Some(err);
                break;
            }
        };

        if let Some(pb::host_envelope::Payload::HostCallResponse(resp)) = &env.payload {
            tr.deliver_response(env.request_id, resp.clone());
            continue;
        }

        if matches!(env.payload, Some(pb::host_envelope::Payload::Shutdown(_))) {
            let out = dispatch_envelope(Some(plugin.as_ref()), Some(&host), Some(env));
            let _ = tr.write_envelope(&out);
            break;
        }

        let plug_clone = plugin.clone();
        let host_clone = host.clone();
        let tr_clone = tr.clone();
        handles.push(thread::spawn(move || {
            let out = dispatch_envelope(Some(plug_clone.as_ref()), Some(&host_clone), Some(env));
            let _ = tr_clone.write_envelope(&out);
        }));
    }

    tr.close_all_pending();
    for h in handles {
        let _ = h.join();
    }

    match read_err {
        Some(err) => Err(err),
        None => Ok(()),
    }
}

struct PendingState {
    closed: bool,
    map: HashMap<u64, mpsc::SyncSender<pb::HostCallResponse>>,
}

struct NativeTransport<W> {
    writer: Mutex<W>,
    next_id: AtomicU64,
    pending: Mutex<PendingState>,
}

impl<W: Write> NativeTransport<W> {
    fn write_envelope(&self, env: &pb::PluginEnvelope) -> Result<(), FramingError> {
        let mut w = self.writer.lock();
        write_frame(&mut *w, env)
    }

    fn deliver_response(&self, req_id: u64, resp: pb::HostCallResponse) {
        let tx = self.pending.lock().map.remove(&req_id);
        if let Some(tx) = tx {
            let _ = tx.send(resp);
        }
    }

    fn close_all_pending(&self) {
        let mut st = self.pending.lock();
        st.closed = true;
        st.map.clear();
    }
}

impl<W: Write + Send + 'static> HostTransport for NativeTransport<W> {
    fn call(&self, mut req: pb::PluginEnvelope) -> Result<pb::HostCallResponse, SdkError> {
        let req_id = self.next_id.fetch_add(1, Ordering::Relaxed) + 1;
        req.request_id = req_id;

        let (tx, rx) = mpsc::sync_channel(1);
        {
            let mut st = self.pending.lock();
            if st.closed {
                return Err(ApiError::new(
                    pb::ErrorCode::HostNotReady,
                    "native plugin IPC connection closed",
                )
                .into());
            }
            st.map.insert(req_id, tx);
        }

        if let Err(err) = self.write_envelope(&req) {
            self.pending.lock().map.remove(&req_id);
            return Err(err.into());
        }

        rx.recv().map_err(|_| {
            ApiError::new(
                pb::ErrorCode::HostNotReady,
                "native plugin IPC connection closed while awaiting host response",
            )
            .into()
        })
    }
}

#[cfg(test)]
mod tests {
    use std::net::TcpListener;
    use std::sync::mpsc;
    use std::thread;

    use parking_lot::Mutex;
    use tc_proto::plugin::v1 as pb;

    use super::*;
    use crate::framing::{read_frame, write_frame};
    use crate::host::Host;

    struct DuplexEchoPlugin {
        host: Mutex<Option<Arc<Host>>>,
        events: Mutex<Vec<pb::StreamEvent>>,
    }

    impl Plugin for DuplexEchoPlugin {
        fn manifest(&self) -> Option<pb::Manifest> {
            Some(pb::Manifest {
                uuid: "com.example.echo".into(),
                name: "Echo".into(),
                version: "1.0.0".into(),
                ..Default::default()
            })
        }

        fn init(&self, host: &Arc<Host>) -> Result<(), SdkError> {
            *self.host.lock() = Some(host.clone());
            host.log(pb::LogLevel::Info, "initialized");
            Ok(())
        }

        fn on_event(&self, ev: pb::StreamEvent) -> Result<(), SdkError> {
            let text = format!("hello {}", ev.display_name);
            let username = ev.user_name.clone();
            self.events.lock().push(ev);
            let h = self.host.lock().clone();
            if let Some(h) = h {
                h.speak(text, "", 1.0, 0, username)?;
            }
            Ok(())
        }
    }

    // Mirrors Go: TestServeConnFullDuplexPipe
    #[test]
    fn serve_conn_full_duplex_pipe() {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
        let addr = listener.local_addr().unwrap();

        let plugin_thread = thread::spawn(move || {
            let (stream, _) = listener.accept().expect("accept");
            let plug = Arc::new(DuplexEchoPlugin {
                host: Mutex::new(None),
                events: Mutex::new(Vec::new()),
            });
            serve_tcp(stream, plug).expect("serve_tcp");
        });

        let host_stream = TcpStream::connect(addr).expect("connect");
        let mut host_read = host_stream.try_clone().expect("clone read");
        let host_write = Arc::new(Mutex::new(host_stream));

        let send_to_plugin = {
            let hw = host_write.clone();
            move |env: pb::HostEnvelope| {
                let mut w = hw.lock();
                write_frame(&mut *w, &env).expect("write to plugin");
            }
        };

        let logs = Arc::new(Mutex::new(Vec::<String>::new()));
        let spoken = Arc::new(Mutex::new(Vec::<String>::new()));
        let (ack_tx, ack_rx) = mpsc::channel::<pb::PluginEnvelope>();

        let logs_r = logs.clone();
        let spoken_r = spoken.clone();
        let send_reply = send_to_plugin.clone();
        let reader_thread = thread::spawn(move || loop {
            let env: pb::PluginEnvelope = match read_frame(&mut host_read) {
                Ok(e) => e,
                Err(_) => return,
            };
            match &env.payload {
                Some(pb::plugin_envelope::Payload::Log(log)) => {
                    logs_r.lock().push(log.message.clone());
                    send_reply(pb::HostEnvelope {
                        request_id: env.request_id,
                        payload: Some(pb::host_envelope::Payload::HostCallResponse(
                            pb::HostCallResponse {
                                ok: true,
                                ..Default::default()
                            },
                        )),
                    });
                }
                Some(pb::plugin_envelope::Payload::Speak(sp)) => {
                    spoken_r.lock().push(sp.text.clone());
                    send_reply(pb::HostEnvelope {
                        request_id: env.request_id,
                        payload: Some(pb::host_envelope::Payload::HostCallResponse(
                            pb::HostCallResponse {
                                ok: true,
                                ..Default::default()
                            },
                        )),
                    });
                }
                _ => {
                    let _ = ack_tx.send(env);
                }
            }
        });

        send_to_plugin(pb::HostEnvelope {
            request_id: 1,
            payload: Some(pb::host_envelope::Payload::GetManifest(
                pb::GetManifestRequest {},
            )),
        });
        let m_env = ack_rx.recv().expect("manifest response");
        match m_env.payload {
            Some(pb::plugin_envelope::Payload::Manifest(m)) => {
                assert_eq!(m.manifest.unwrap().uuid, "com.example.echo");
            }
            other => panic!("expected manifest, got {other:?}"),
        }

        send_to_plugin(pb::HostEnvelope {
            request_id: 2,
            payload: Some(pb::host_envelope::Payload::Init(pb::InitRequest::default())),
        });
        let init_ack = ack_rx.recv().expect("init ack");
        assert!(matches!(
            init_ack.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        send_to_plugin(pb::HostEnvelope {
            request_id: 3,
            payload: Some(pb::host_envelope::Payload::OnEvent(pb::OnEventRequest {
                event: Some(pb::on_event_request::Event::StreamEvent(pb::StreamEvent {
                    user_name: "alice".into(),
                    display_name: "Alice".into(),
                    text: "hi".into(),
                    ..Default::default()
                })),
            })),
        });
        let ev_ack = ack_rx.recv().expect("event ack");
        assert!(matches!(
            ev_ack.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        send_to_plugin(pb::HostEnvelope {
            request_id: 4,
            payload: Some(pb::host_envelope::Payload::Shutdown(pb::ShutdownRequest {})),
        });
        let sd_ack = ack_rx.recv().expect("shutdown ack");
        assert!(matches!(
            sd_ack.payload,
            Some(pb::plugin_envelope::Payload::Ack(pb::AckResponse {
                ok: true,
                ..
            }))
        ));

        plugin_thread.join().expect("plugin thread");
        let _ = host_write.lock().shutdown(std::net::Shutdown::Both);
        reader_thread.join().expect("reader thread");

        assert_eq!(*logs.lock(), vec!["initialized"]);
        assert_eq!(*spoken.lock(), vec!["hello Alice"]);
    }
}
