# Builds internal/dogma/engine.wasm, always the same bytes: see build.sh.
# Another Rust or engine version gives another file; commit both together.
FROM rust:1-slim-bookworm@sha256:47145dcd375f5f2a29b245a79009b5a341c6001cf42e9bff5f5e5ab9f4abf16a AS build
RUN rustup target add wasm32-unknown-unknown
WORKDIR /engine
COPY Cargo.toml Cargo.lock ./
COPY src ./src
RUN cargo build --release --locked --target wasm32-unknown-unknown

FROM scratch
COPY --chmod=644 --from=build /engine/target/wasm32-unknown-unknown/release/eve_mcp_engine.wasm /engine.wasm
