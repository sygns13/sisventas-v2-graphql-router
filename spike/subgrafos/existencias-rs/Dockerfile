ARG SV_IMG_RUST=rust:1.100-slim-trixie
FROM ${SV_IMG_RUST} AS build
WORKDIR /src
COPY Cargo.toml Cargo.lock ./
COPY src ./src
RUN cargo build --release --locked && cp target/release/existencias /existencias

FROM gcr.io/distroless/cc-debian13:nonroot
COPY --from=build /existencias /existencias
EXPOSE 8080
ENTRYPOINT ["/existencias"]
