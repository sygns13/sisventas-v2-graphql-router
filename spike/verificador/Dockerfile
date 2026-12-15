# Imagen del verificador: dependencias descargadas en el build (la red del spike es interna).
ARG SV_IMG_GO_TEST
ARG SV_IMG_DISTROLESS
FROM ${SV_IMG_GO_TEST} AS base
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && go test -c -o /verificador.test . && CGO_ENABLED=0 go build -o /emisor ./cmd/emisor

FROM ${SV_IMG_DISTROLESS} AS emisor
COPY --from=base /emisor /emisor
ENTRYPOINT ["/emisor"]

FROM base AS verificador
ENTRYPOINT ["/verificador.test", "-test.v"]
