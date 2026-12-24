use std::path::PathBuf;

fn main() {
    let manifest_dir = PathBuf::from(std::env::var("CARGO_MANIFEST_DIR").unwrap());
    let proto_root = manifest_dir.join("..").join("..").join("..").join("proto");

    let control_protos = [proto_root.join("control/v1/control.proto")];
    let plugin_protos = [
        proto_root.join("plugin/v1/bot.proto"),
        proto_root.join("plugin/v1/envelope.proto"),
        proto_root.join("plugin/v1/eventlog.proto"),
        proto_root.join("plugin/v1/export.proto"),
        proto_root.join("plugin/v1/llm.proto"),
        proto_root.join("plugin/v1/manifest.proto"),
        proto_root.join("plugin/v1/ui.proto"),
        proto_root.join("plugin/v1/version.proto"),
    ];

    for p in control_protos.iter().chain(plugin_protos.iter()) {
        println!("cargo:rerun-if-changed={}", p.display());
    }

    prost_build::Config::new()
        .compile_protos(&control_protos, &[&proto_root])
        .expect("compile control/v1 protos");

    prost_build::Config::new()
        .compile_protos(&plugin_protos, &[&proto_root])
        .expect("compile plugin/v1 protos");
}
