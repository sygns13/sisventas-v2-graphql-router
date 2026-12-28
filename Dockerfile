# syntax=docker/dockerfile:1
# Imagen del router: Cosmo (versión de go.mod) + svtenant, con la configuración, el supergrafo de supergrafo.lock y las
# operaciones persistidas dentro. Las imágenes base se fijan en plataforma/versions.env (SV_IMG_GO, SV_IMG_DISTROLESS).
ARG SV_IMG_GO
ARG SV_IMG_DISTROLESS

FROM ${SV_IMG_GO} AS build
ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w -X github.com/wundergraph/cosmo/router/core.Version=0.386.0" -o /out/graphql-router ./cmd/graphql-router

FROM ${SV_IMG_DISTROLESS}
COPY --from=build /out/graphql-router /graphql-router
COPY config/config.yaml /config/config.yaml
COPY grafo/supergrafo.json /grafo/supergrafo.json
COPY ops /ops
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/graphql-router"]
